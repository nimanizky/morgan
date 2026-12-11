package mailsource

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"

	"golang.org/x/oauth2"
)

// Login runs Google's desktop OAuth flow (loopback redirect + PKCE) and saves
// the refresh token. It returns the address of the account that was linked.
func Login(ctx context.Context, credentialsFile, tokenFile string, show func(authURL string)) (string, error) {
	cfg, err := OAuthConfig(credentialsFile)
	if err != nil {
		return "", err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer ln.Close()
	cfg.RedirectURL = "http://" + ln.Addr().String()

	state, verifier := rand.Text(), oauth2.GenerateVerifier()
	type result struct {
		code string
		err  error
	}
	results := make(chan result, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("state") != state {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		res := result{code: q.Get("code")}
		if res.code == "" {
			res.err = errors.New("login was not approved: " + q.Get("error"))
		}
		fmt.Fprintln(w, "Done. You can close this tab and return to the terminal.")
		select {
		case results <- res:
		default:
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	show(cfg.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.ApprovalForce, oauth2.S256ChallengeOption(verifier)))

	var res result
	select {
	case res = <-results:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if res.err != nil {
		return "", res.err
	}
	tok, err := cfg.Exchange(ctx, res.code, oauth2.VerifierOption(verifier))
	if err != nil {
		return "", fmt.Errorf("exchange code: %w", err)
	}
	raw, err := json.Marshal(tok)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(tokenFile), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(tokenFile, raw, 0o600); err != nil {
		return "", err
	}

	var profile struct {
		EmailAddress string `json:"emailAddress"`
	}
	g := newGmail(cfg.Client(ctx, tok), gmailAPI, "")
	if err := g.get(ctx, "/profile", nil, &profile); err != nil {
		return "", fmt.Errorf("token saved, but reading the profile failed (is the Gmail API enabled?): %w", err)
	}
	return profile.EmailAddress, nil
}
