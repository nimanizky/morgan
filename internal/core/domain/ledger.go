// Package domain holds the business types and rules: double-entry ledger,
// credit card cycles and parsed emails. It imports no database or protocol code.
package domain

import (
	"errors"
	"time"
)

type AccountKind string

const (
	Asset      AccountKind = "asset"
	Liability  AccountKind = "liability"
	Investment AccountKind = "investment"
	Income     AccountKind = "income"
	Expense    AccountKind = "expense"
	Equity     AccountKind = "equity"
)

// IsBalanceSheet reports whether the account holds money you have or owe
// (as opposed to income/expense/equity categories).
func (k AccountKind) IsBalanceSheet() bool {
	return k == Asset || k == Liability || k == Investment
}

type Account struct {
	ID          int64       `json:"id"`
	Code        string      `json:"code"`
	Name        string      `json:"name"`
	Kind        AccountKind `json:"kind"`
	Institution string      `json:"institution,omitempty"`
	Currency    string      `json:"currency"`
}

type Posting struct {
	AccountCode string `json:"account"`
	Amount      int64  `json:"amount"`
	Memo        string `json:"memo,omitempty"`
}

type Transaction struct {
	ID          int64     `json:"id"`
	OccurredAt  time.Time `json:"occurred_at"`
	Description string    `json:"description"`
	Merchant    string    `json:"merchant,omitempty"`
	Category    string    `json:"category,omitempty"`
	Kind        string    `json:"kind"`
	Source      string    `json:"source"`
	Status      string    `json:"status"`
	ExternalRef string    `json:"external_ref,omitempty"`
	Postings    []Posting `json:"postings"`
}

// NewTransaction is a transaction that is not stored yet.
type NewTransaction struct {
	OccurredAt       time.Time
	Description      string
	Merchant         string
	Category         string
	Kind             string // expense | income | transfer | cc_payment | opening | adjustment
	Source           string // email | mcp | rpc | statement | manual | import | telegram
	Status           string // defaults to confirmed
	ExternalRef      string
	InboundMessageID *int64
	IdempotencyKey   string
	Note             string
	Postings         []Posting
}

var (
	ErrUnbalanced     = errors.New("postings must sum to zero")
	ErrTooFewPostings = errors.New("a transaction needs at least two postings")
	ErrUnknownAccount = errors.New("unknown account")
	ErrTokenInvalid   = errors.New("confirmation token is unknown, expired or already used")
)

// Validate checks the invariants the DB trigger also enforces, so callers get a
// clean error before touching the database.
func (t NewTransaction) Validate() error {
	if len(t.Postings) < 2 {
		return ErrTooFewPostings
	}
	var sum int64
	for _, p := range t.Postings {
		if p.Amount == 0 {
			return errors.New("posting amount cannot be zero")
		}
		sum += p.Amount
	}
	if sum != 0 {
		return ErrUnbalanced
	}
	if t.Description == "" {
		return errors.New("description is required")
	}
	if t.OccurredAt.IsZero() {
		return errors.New("occurred_at is required")
	}
	return nil
}

type BalanceStatus string

const (
	StatusOK        BalanceStatus = "ok"        // computed matches the last real balance
	StatusDiff      BalanceStatus = "diff"      // mismatch: needs reconciliation
	StatusStale     BalanceStatus = "stale"     // matched, but the last check is old
	StatusUnchecked BalanceStatus = "unchecked" // never checked against a real balance
)

type Balance struct {
	Account          Account       `json:"account"`
	Computed         int64         `json:"computed"`
	LastCheckAt      *time.Time    `json:"last_check_at,omitempty"`
	LastCheckBalance *int64        `json:"last_check_balance,omitempty"`
	LastCheckSource  string        `json:"last_check_source,omitempty"`
	ComputedAtCheck  *int64        `json:"computed_at_check,omitempty"`
	Diff             *int64        `json:"diff,omitempty"` // real - computed, at check time
	Status           BalanceStatus `json:"status"`
}

// BalanceStatusFor compares the last real balance check with the computed one.
func BalanceStatusFor(diff *int64, lastCheck *time.Time, now time.Time, staleAfter time.Duration) BalanceStatus {
	switch {
	case lastCheck == nil:
		return StatusUnchecked
	case diff != nil && *diff != 0:
		return StatusDiff
	case now.Sub(*lastCheck) > staleAfter:
		return StatusStale
	default:
		return StatusOK
	}
}

// TransactionFilter narrows a transaction listing. Zero values mean "any".
type TransactionFilter struct {
	AccountCode string
	From, To    *time.Time
	Search      string
	Limit       int
}
