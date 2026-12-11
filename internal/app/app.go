// Package app wires the adapters into the use cases. It is the only place that
// knows which implementation sits behind each port.
package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nimanizky/morgan/internal/adapter/bankmail"
	mcphandler "github.com/nimanizky/morgan/internal/adapter/handler/mcp"
	"github.com/nimanizky/morgan/internal/adapter/handler/rpc"
	"github.com/nimanizky/morgan/internal/adapter/repository/postgres"
	"github.com/nimanizky/morgan/internal/core/usecase"
)

type Options struct {
	DatabaseURL string
	Location    *time.Location
	StaleAfter  time.Duration
	Owner       string // your name as banks print it
	Log         *slog.Logger
}

type App struct {
	pool         *pgxpool.Pool
	Transactions *usecase.Transactions
	Accounts     *usecase.Accounts
	CreditCards  *usecase.CreditCards
	Ingest       *usecase.Ingest
}

// Migrate applies pending database migrations.
func Migrate(ctx context.Context, url string) error { return postgres.Migrate(ctx, url) }

// New connects to the database and builds the use cases.
func New(ctx context.Context, o Options) (*App, error) {
	pool, err := postgres.Open(ctx, o.DatabaseURL)
	if err != nil {
		return nil, err
	}
	var (
		accounts = postgres.NewAccounts(pool)
		txs      = postgres.NewTransactions(pool)
		cards    = postgres.NewCreditCards(pool)
	)
	a := &App{
		pool:         pool,
		Transactions: usecase.NewTransactions(txs, accounts, postgres.NewPending(pool), o.Location),
		Accounts:     usecase.NewAccounts(accounts, o.Location, o.StaleAfter),
		CreditCards:  usecase.NewCreditCards(cards, accounts, o.Location),
	}
	a.Ingest = usecase.NewIngest(usecase.IngestDeps{
		Inbox:        postgres.NewInbox(pool),
		Transactions: txs,
		Record:       a.Transactions,
		Orders:       postgres.NewOrders(pool),
		Cards:        cards,
		Parsers:      bankmail.All(o.Owner),
		Log:          o.Log,
	})
	return a, nil
}

func (a *App) Close() { a.pool.Close() }

// Ping reports whether the database is reachable.
func (a *App) Ping(ctx context.Context) error { return a.pool.Ping(ctx) }

// MCP and RPC are the use cases each handler needs.
func (a *App) MCP() mcphandler.UseCases {
	return mcphandler.UseCases{Transactions: a.Transactions, Accounts: a.Accounts, CreditCards: a.CreditCards}
}

func (a *App) RPC() rpc.UseCases {
	return rpc.UseCases{Transactions: a.Transactions, Accounts: a.Accounts, CreditCards: a.CreditCards}
}
