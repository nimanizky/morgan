// Command morgan runs the finance backend.
//
//	morgan migrate   apply database migrations
//	morgan serve     migrate, then serve MCP on /mcp and RPC (Connect/gRPC)
//	morgan ingest    process MORGAN_EML_DIR and Gmail once
//	morgan gmail-login  link the finance Gmail account (read-only)
package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	mcphandler "github.com/nimanizky/morgan/internal/adapter/handler/mcp"
	"github.com/nimanizky/morgan/internal/adapter/handler/rpc"
	"github.com/nimanizky/morgan/internal/adapter/mailsource"
	"github.com/nimanizky/morgan/internal/app"
	"github.com/nimanizky/morgan/internal/config"
	"github.com/nimanizky/morgan/internal/core/port"
	"github.com/nimanizky/morgan/internal/core/usecase"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, log, os.Args[1:]); err != nil {
		log.Error("morgan", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger, args []string) error {
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	if cmd != "serve" && cmd != "migrate" && cmd != "ingest" && cmd != "gmail-login" {
		return fmt.Errorf("unknown command %q (serve, migrate, ingest, gmail-login)", cmd)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cmd == "gmail-login" {
		email, err := mailsource.Login(ctx, cfg.GmailCredentials, cfg.GmailToken, func(u string) {
			fmt.Printf("Open this URL and sign in with the finance Gmail account:\n\n%s\n\n", u)
		})
		if err != nil {
			return err
		}
		fmt.Println("Linked", email)
		return nil
	}
	if cfg.DatabaseURL == "" {
		return errors.New("MORGAN_DATABASE_URL is required")
	}
	if err := app.Migrate(ctx, cfg.DatabaseURL); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if cmd == "migrate" {
		return nil
	}

	a, err := app.New(ctx, app.Options{DatabaseURL: cfg.DatabaseURL, Location: cfg.Location,
		StaleAfter: cfg.StaleAfter, Owner: cfg.OwnerName, Log: log})
	if err != nil {
		return err
	}
	defer a.Close()

	var gmail *mailsource.Gmail
	if _, err := os.Stat(cfg.GmailToken); err == nil {
		if gmail, err = mailsource.NewGmail(ctx, cfg.GmailCredentials, cfg.GmailToken, cfg.GmailQuery); err != nil {
			return err
		}
	}

	if cmd == "ingest" {
		var fetchers []port.Fetcher
		if cfg.EmlDir != "" {
			fetchers = append(fetchers, mailsource.EmlDir{Dir: cfg.EmlDir})
		}
		if gmail != nil {
			fetchers = append(fetchers, gmail)
		}
		if len(fetchers) == 0 {
			return errors.New("nothing to ingest: set MORGAN_EML_DIR or run gmail-login")
		}
		for _, f := range fetchers {
			st, err := a.Ingest.Run(ctx, f)
			if err != nil {
				return err
			}
			log.Info("ingest done", "source", fmt.Sprintf("%T", f), "stats", fmt.Sprintf("%+v", st))
		}
		return nil
	}

	// Without a token, only loopback is allowed: the ledger must never be
	// reachable unauthenticated from a network.
	if cfg.MCPToken == "" && !isLoopback(cfg.HTTPAddr) {
		return errors.New("set MORGAN_MCP_TOKEN, or bind MORGAN_HTTP_ADDR to 127.0.0.1")
	}

	server := mcphandler.New(a.MCP())
	mux := http.NewServeMux()
	mux.Handle("/mcp", requireBearer(cfg.MCPToken,
		mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
			// Behind a proxy such as Tailscale Funnel the Host header is not
			// localhost; with a token set, auth covers DNS rebinding instead.
			&mcp.StreamableHTTPOptions{DisableLocalhostProtection: cfg.MCPToken != ""})))
	rpc.Register(mux, a.RPC(), func(h http.Handler) http.Handler { return requireBearer(cfg.MCPToken, h) })
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := a.Ping(r.Context()); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})

	if gmail != nil {
		go poll(ctx, log, a.Ingest, gmail, cfg.GmailPoll)
	} else {
		log.Info("gmail not linked, no polling (run gmail-login)")
	}

	srv := &http.Server{Addr: cfg.HTTPAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	// gRPC clients need HTTP/2, also without TLS (local and Tailscale use).
	srv.Protocols = new(http.Protocols)
	srv.Protocols.SetHTTP1(true)
	srv.Protocols.SetUnencryptedHTTP2(true)
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Info("listening", "addr", cfg.HTTPAddr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// poll ingests new mail until ctx ends. Errors are logged and retried on the
// next tick; "invalid_grant" means gmail-login has to be run again.
func poll(ctx context.Context, log *slog.Logger, p *usecase.Ingest, f port.Fetcher, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if st, err := p.Run(ctx, f); err != nil {
			log.Error("gmail poll", "err", err)
		} else if st.Parsed+st.Failed+st.Errors > 0 {
			log.Info("gmail poll", "stats", fmt.Sprintf("%+v", st))
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func requireBearer(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
