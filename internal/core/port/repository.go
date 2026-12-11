// Package port holds the interfaces the core needs from the outside world.
// Adapters implement them.
package port

import (
	"context"
	"time"

	"github.com/nimanizky/morgan/internal/core/domain"
)

// TransactionRepository stores transactions together with their postings.
type TransactionRepository interface {
	// Create inserts t atomically. If its IdempotencyKey is already used it
	// returns the existing id and created=false.
	Create(ctx context.Context, t domain.NewTransaction) (id int64, created bool, err error)
	List(ctx context.Context, f domain.TransactionFilter) ([]domain.Transaction, error)

	// ClaimTransferSide finds a transfer of amount from->to within a day of
	// around that has no email from side yet, marks that side as seen and
	// returns its id, or 0 when there is none.
	ClaimTransferSide(ctx context.Context, from, to, side string, amount int64, around time.Time) (int64, error)
	// ChargesToReverse returns expenses of amount on account in the week up to
	// at, ones at exactly that time first.
	ChargesToReverse(ctx context.Context, account string, amount int64, at time.Time) ([]Charge, error)
	Void(ctx context.Context, id int64) error
}

// Charge is a candidate for a reversal.
type Charge struct {
	ID    int64
	Exact bool // happened at exactly the time the reversal names
}

type AccountRepository interface {
	// List returns active accounts, optionally limited to some kinds.
	List(ctx context.Context, kinds ...domain.AccountKind) ([]domain.Account, error)
	// BalanceAt sums non-void postings up to and including at; nil means all.
	BalanceAt(ctx context.Context, accountID int64, at *time.Time) (int64, error)
	// LastBalanceCheck returns nil when the account was never checked.
	LastBalanceCheck(ctx context.Context, accountID int64) (*BalanceCheck, error)
	AddBalanceCheck(ctx context.Context, accountCode string, c BalanceCheck) (int64, error)
}

// BalanceCheck is a real balance seen in an app, statement or screenshot.
type BalanceCheck struct {
	AsOf    time.Time
	Balance int64
	Source  string
	Note    string
}

type CreditCardRepository interface {
	Cards(ctx context.Context) ([]Card, error)
	SetProfile(ctx context.Context, accountCode string, statementDay, dueOffsetDays int, limit *int64) error
	// NetCharges is what was charged in [from, to), payments excluded.
	NetCharges(ctx context.Context, accountID int64, from, to time.Time) (int64, error)
	PaymentsSince(ctx context.Context, accountID int64, from time.Time) (int64, error)
	// AmountDue returns the bank's statement for periodEnd, ok=false if none.
	AmountDue(ctx context.Context, accountID int64, periodEnd time.Time) (due int64, minimum *int64, ok bool, err error)
	SaveStatement(ctx context.Context, s domain.CardStatement) error
}

// Card is a credit card account with its billing profile.
type Card struct {
	Account       domain.Account
	StatementDay  int
	DueOffsetDays int
	CreditLimit   *int64
}

// InboxRepository keeps the raw emails and their parse status.
type InboxRepository interface {
	// Store saves m. fresh=false means it was already processed successfully;
	// unsuccessful ones are returned again so they can be retried.
	Store(ctx context.Context, m domain.Message) (id int64, fresh bool, err error)
	SetStatus(ctx context.Context, id int64, status, parser string, parseErr error) error
}

// OrderRepository keeps merchant order emails and links them to charges.
type OrderRepository interface {
	// Add returns added=false for an order that is already stored.
	Add(ctx context.Context, inboundID int64, o domain.Order) (id int64, added bool, err error)
	UnmatchedByTotal(ctx context.Context, total int64) ([]int64, error)
	// Candidates returns at most two unlinked charges that could be this order.
	Candidates(ctx context.Context, orderID int64) ([]int64, error)
	SuggestMatch(ctx context.Context, orderID, transactionID int64) error
}

// PendingRepository holds previewed writes until they are confirmed.
type PendingRepository interface {
	Save(ctx context.Context, token, action string, payload []byte, expiresAt time.Time) error
	// Consume marks the token used and returns its payload, or
	// domain.ErrTokenInvalid.
	Consume(ctx context.Context, token, action string) ([]byte, error)
}
