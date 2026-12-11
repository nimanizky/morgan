// Package mcpserver exposes the ledger to MCP clients (Claude, ChatGPT, the
// Telegram bot). Reads are free; transaction writes are preview → confirm.
package mcpserver

import (
	"context"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nimanizky/morgan/internal/ledger"
)

type Options struct {
	Location   *time.Location
	StaleAfter time.Duration
}

type accountsOut struct {
	Accounts []ledger.Account `json:"accounts"`
}

type balancesOut struct {
	Balances []ledger.Balance `json:"balances"`
}

type cardsOut struct {
	Cards []ledger.CreditCardStatus `json:"cards"`
}

type listIn struct {
	Account string `json:"account,omitempty" jsonschema:"account code to filter on"`
	From    string `json:"from,omitempty" jsonschema:"YYYY-MM-DD, inclusive"`
	To      string `json:"to,omitempty" jsonschema:"YYYY-MM-DD, inclusive"`
	Search  string `json:"search,omitempty" jsonschema:"text in description or merchant"`
	Limit   int    `json:"limit,omitempty" jsonschema:"default 50, max 500"`
}

type listOut struct {
	Transactions []ledger.Transaction `json:"transactions"`
}

type previewIn struct {
	ledger.Entry
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"stable id for this entry so a retry does not record it twice"`
}

type previewOut struct {
	Token     string           `json:"token"`
	ExpiresAt time.Time        `json:"expires_at"`
	Postings  []ledger.Posting `json:"postings"`
	Summary   string           `json:"summary"`
}

type confirmIn struct {
	Token string `json:"token" jsonschema:"token returned by preview_transaction"`
}

type confirmOut struct {
	TransactionID int64 `json:"transaction_id"`
	Created       bool  `json:"created" jsonschema:"false when the idempotency key was already recorded"`
}

type balanceCheckIn struct {
	Account string `json:"account" jsonschema:"account code"`
	Balance int64  `json:"balance" jsonschema:"the real balance in rupiah; negative for money owed on a credit card"`
	AsOf    string `json:"as_of,omitempty" jsonschema:"YYYY-MM-DD or YYYY-MM-DD HH:MM; default now"`
	Source  string `json:"source,omitempty" jsonschema:"manual, screenshot, statement or email; default manual"`
}

type balanceCheckOut struct {
	ID int64 `json:"id"`
}

type cardIn struct {
	Account       string `json:"account" jsonschema:"credit card account code, e.g. jenius-cc"`
	StatementDay  int    `json:"statement_day" jsonschema:"day of month the statement is cut, 1-31"`
	DueOffsetDays int    `json:"due_offset_days" jsonschema:"days from statement date to due date"`
	CreditLimit   *int64 `json:"credit_limit,omitempty"`
}

type okOut struct {
	OK bool `json:"ok"`
}

// pendingTx is what a preview stores until it is confirmed.
type pendingTx struct {
	Tx ledger.NewTransaction
}

const (
	actionTx   = "transaction"
	previewTTL = 15 * time.Minute
)

// New builds the MCP server with all tools registered.
func New(store *ledger.Store, o Options) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "morgan", Version: "0.1.0"}, nil)
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}

	mcp.AddTool(s, &mcp.Tool{Name: "list_accounts", Description: "List accounts and categories with their codes.", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, accountsOut, error) {
			a, err := store.ListAccounts(ctx)
			return nil, accountsOut{Accounts: a}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_balances", Description: "Computed balance per account versus the last real balance seen, with status ok, diff, stale or unchecked. Rupiah; negative means owed.", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, balancesOut, error) {
			b, err := store.Balances(ctx, time.Now(), o.StaleAfter)
			return nil, balancesOut{Balances: b}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "list_transactions", Description: "List transactions, newest first.", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, in listIn) (*mcp.CallToolResult, listOut, error) {
			f := ledger.TransactionFilter{AccountCode: in.Account, Search: in.Search, Limit: in.Limit}
			if in.From != "" {
				t, err := ledger.ParseLocalTime(in.From, o.Location)
				if err != nil {
					return nil, listOut{}, err
				}
				f.From = &t
			}
			if in.To != "" {
				t, err := ledger.ParseLocalTime(in.To, o.Location)
				if err != nil {
					return nil, listOut{}, err
				}
				end := t.AddDate(0, 0, 1)
				f.To = &end
			}
			txs, err := store.ListTransactions(ctx, f)
			return nil, listOut{Transactions: txs}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_credit_card_status", Description: "Per card: outstanding, current cycle spend, amount due, due date and days left.", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, cardsOut, error) {
			c, err := store.CreditCardStatuses(ctx, time.Now())
			return nil, cardsOut{Cards: c}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "preview_transaction", Description: "Validate a new transaction and return a token. Nothing is recorded until confirm_transaction. Show the summary to the user first."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in previewIn) (*mcp.CallToolResult, previewOut, error) {
			tx, err := in.Entry.Build(time.Now(), o.Location, "mcp")
			if err != nil {
				return nil, previewOut{}, err
			}
			if in.IdempotencyKey != "" {
				tx.IdempotencyKey = "mcp:" + in.IdempotencyKey
			}
			if err := checkAccounts(ctx, store, tx.Postings); err != nil {
				return nil, previewOut{}, err
			}
			token, exp, err := store.SavePending(ctx, actionTx, pendingTx{Tx: tx}, previewTTL)
			if err != nil {
				return nil, previewOut{}, err
			}
			return nil, previewOut{
				Token: token, ExpiresAt: exp, Postings: tx.Postings,
				Summary: fmt.Sprintf("%s Rp%d: %s on %s", tx.Kind, abs(in.Amount), tx.Description,
					tx.OccurredAt.In(o.Location).Format("2006-01-02 15:04")),
			}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "confirm_transaction", Description: "Record a previewed transaction."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in confirmIn) (*mcp.CallToolResult, confirmOut, error) {
			var p pendingTx
			if err := store.ConsumePending(ctx, in.Token, actionTx, &p); err != nil {
				return nil, confirmOut{}, err
			}
			id, created, err := store.CreateTransaction(ctx, p.Tx)
			return nil, confirmOut{TransactionID: id, Created: created}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "record_balance_check", Description: "Record the real balance of an account as seen by the user (app, screenshot, e-statement). Does not change transactions."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in balanceCheckIn) (*mcp.CallToolResult, balanceCheckOut, error) {
			at := time.Now()
			if in.AsOf != "" {
				var err error
				if at, err = ledger.ParseLocalTime(in.AsOf, o.Location); err != nil {
					return nil, balanceCheckOut{}, err
				}
				if len(in.AsOf) == len("2006-01-02") { // a bare date means end of that day
					at = at.AddDate(0, 0, 1).Add(-time.Second)
				}
			}
			src := in.Source
			if src == "" {
				src = "manual"
			}
			id, err := store.RecordBalanceAssertion(ctx, in.Account, at, in.Balance, src, "")
			return nil, balanceCheckOut{ID: id}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "set_credit_card", Description: "Set a credit card's statement day and days until due."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in cardIn) (*mcp.CallToolResult, okOut, error) {
			err := store.SetCreditCardProfile(ctx, in.Account, in.StatementDay, in.DueOffsetDays, in.CreditLimit)
			return nil, okOut{OK: err == nil}, err
		})

	return s
}

// checkAccounts rejects unknown codes at preview time rather than at confirm.
func checkAccounts(ctx context.Context, store *ledger.Store, ps []ledger.Posting) error {
	accts, err := store.ListAccounts(ctx)
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(accts))
	for _, a := range accts {
		known[a.Code] = true
	}
	for _, p := range ps {
		if !known[p.AccountCode] {
			return fmt.Errorf("%w: %s", ledger.ErrUnknownAccount, p.AccountCode)
		}
	}
	return nil
}

func abs(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
