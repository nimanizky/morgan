// Package mcphandler exposes the use cases to MCP clients (Claude, ChatGPT, the
// Telegram bot). Reads are free; transaction writes are preview → confirm.
package mcphandler

import (
	"context"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nimanizky/morgan/internal/core/domain"
	"github.com/nimanizky/morgan/internal/core/usecase"
)

// UseCases is what the handler calls.
type UseCases struct {
	Transactions *usecase.Transactions
	Accounts     *usecase.Accounts
	CreditCards  *usecase.CreditCards
}

type accountsOut struct {
	Accounts []domain.Account `json:"accounts"`
}

type balancesOut struct {
	Balances []domain.Balance `json:"balances"`
}

type cardsOut struct {
	Cards []domain.CreditCardStatus `json:"cards"`
}

type listIn struct {
	Account string `json:"account,omitempty" jsonschema:"account code to filter on"`
	From    string `json:"from,omitempty" jsonschema:"YYYY-MM-DD, inclusive"`
	To      string `json:"to,omitempty" jsonschema:"YYYY-MM-DD, inclusive"`
	Search  string `json:"search,omitempty" jsonschema:"text in description or merchant"`
	Limit   int    `json:"limit,omitempty" jsonschema:"default 50, max 500"`
}

type listOut struct {
	Transactions []domain.Transaction `json:"transactions"`
}

type previewIn struct {
	domain.Entry
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"stable id for this entry so a retry does not record it twice"`
}

type previewOut struct {
	Token     string           `json:"token"`
	ExpiresAt time.Time        `json:"expires_at"`
	Postings  []domain.Posting `json:"postings"`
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

// New builds the MCP server with all tools registered.
func New(uc UseCases) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "morgan", Version: "0.1.0"}, nil)
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}

	mcp.AddTool(s, &mcp.Tool{Name: "list_accounts", Description: "List accounts and categories with their codes.", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, accountsOut, error) {
			a, err := uc.Accounts.List(ctx)
			return nil, accountsOut{Accounts: a}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_balances", Description: "Computed balance per account versus the last real balance seen, with status ok, diff, stale or unchecked. Rupiah; negative means owed.", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, balancesOut, error) {
			b, err := uc.Accounts.Balances(ctx, time.Now())
			return nil, balancesOut{Balances: b}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "list_transactions", Description: "List transactions, newest first.", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, in listIn) (*mcp.CallToolResult, listOut, error) {
			txs, err := uc.Transactions.List(ctx, usecase.ListQuery{
				Account: in.Account, From: in.From, To: in.To, Search: in.Search, Limit: in.Limit})
			return nil, listOut{Transactions: txs}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_credit_card_status", Description: "Per card: outstanding, current cycle spend, amount due, due date and days left.", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, cardsOut, error) {
			c, err := uc.CreditCards.Statuses(ctx, time.Now())
			return nil, cardsOut{Cards: c}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "preview_transaction", Description: "Validate a new transaction and return a token. Nothing is recorded until confirm_transaction. Show the summary to the user first."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in previewIn) (*mcp.CallToolResult, previewOut, error) {
			p, err := uc.Transactions.Preview(ctx, in.Entry, in.IdempotencyKey, "mcp")
			if err != nil {
				return nil, previewOut{}, err
			}
			return nil, previewOut{Token: p.Token, ExpiresAt: p.ExpiresAt, Postings: p.Postings, Summary: p.Summary}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "confirm_transaction", Description: "Record a previewed transaction."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in confirmIn) (*mcp.CallToolResult, confirmOut, error) {
			id, created, err := uc.Transactions.Confirm(ctx, in.Token)
			return nil, confirmOut{TransactionID: id, Created: created}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "record_balance_check", Description: "Record the real balance of an account as seen by the user (app, screenshot, e-statement). Does not change transactions."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in balanceCheckIn) (*mcp.CallToolResult, balanceCheckOut, error) {
			id, err := uc.Accounts.RecordCheck(ctx, in.Account, in.Balance, in.AsOf, in.Source)
			return nil, balanceCheckOut{ID: id}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "set_credit_card", Description: "Set a credit card's statement day and days until due."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in cardIn) (*mcp.CallToolResult, okOut, error) {
			err := uc.CreditCards.SetProfile(ctx, in.Account, in.StatementDay, in.DueOffsetDays, in.CreditLimit)
			return nil, okOut{OK: err == nil}, err
		})

	return s
}
