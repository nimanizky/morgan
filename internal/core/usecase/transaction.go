// Package usecase holds the application's operations. MCP, RPC and the email
// poller all go through here.
package usecase

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nimanizky/morgan/internal/core/domain"
	"github.com/nimanizky/morgan/internal/core/port"
)

const (
	actionTx   = "transaction"
	previewTTL = 15 * time.Minute
)

// Transactions lists and records transactions. Writes from clients are
// preview then confirm.
type Transactions struct {
	repo     port.TransactionRepository
	accounts port.AccountRepository
	pending  port.PendingRepository
	loc      *time.Location
}

func NewTransactions(r port.TransactionRepository, a port.AccountRepository, p port.PendingRepository, loc *time.Location) *Transactions {
	return &Transactions{repo: r, accounts: a, pending: p, loc: loc}
}

// Create validates and stores a transaction.
func (u *Transactions) Create(ctx context.Context, t domain.NewTransaction) (int64, bool, error) {
	if err := t.Validate(); err != nil {
		return 0, false, err
	}
	if t.Status == "" {
		t.Status = "confirmed"
	}
	return u.repo.Create(ctx, t)
}

// ListQuery is a listing request; From and To are local dates, both inclusive.
type ListQuery struct {
	Account, From, To, Search string
	Limit                     int
}

func (u *Transactions) List(ctx context.Context, q ListQuery) ([]domain.Transaction, error) {
	f := domain.TransactionFilter{AccountCode: q.Account, Search: q.Search, Limit: q.Limit}
	if q.From != "" {
		t, err := domain.ParseLocalTime(q.From, u.loc)
		if err != nil {
			return nil, err
		}
		f.From = &t
	}
	if q.To != "" {
		t, err := domain.ParseLocalTime(q.To, u.loc)
		if err != nil {
			return nil, err
		}
		end := t.AddDate(0, 0, 1)
		f.To = &end
	}
	return u.repo.List(ctx, f)
}

// Preview is a validated, not yet recorded transaction.
type Preview struct {
	Token     string
	ExpiresAt time.Time
	Postings  []domain.Posting
	Summary   string
}

// pendingTx is what a preview stores until it is confirmed.
type pendingTx struct {
	Tx domain.NewTransaction
}

// Preview validates an entry and returns a token for Confirm. source says
// which client asked ("mcp", "rpc").
func (u *Transactions) Preview(ctx context.Context, e domain.Entry, idempotencyKey, source string) (Preview, error) {
	tx, err := e.Build(time.Now(), u.loc, source)
	if err != nil {
		return Preview{}, err
	}
	if idempotencyKey != "" {
		tx.IdempotencyKey = source + ":" + idempotencyKey
	}
	if err := u.checkAccounts(ctx, tx.Postings); err != nil {
		return Preview{}, err
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return Preview{}, err
	}
	raw, err := json.Marshal(pendingTx{Tx: tx})
	if err != nil {
		return Preview{}, err
	}
	p := Preview{
		Token:     hex.EncodeToString(b),
		ExpiresAt: time.Now().Add(previewTTL),
		Postings:  tx.Postings,
		Summary: fmt.Sprintf("%s Rp%d: %s on %s", tx.Kind, abs(e.Amount), tx.Description,
			tx.OccurredAt.In(u.loc).Format("2006-01-02 15:04")),
	}
	return p, u.pending.Save(ctx, p.Token, actionTx, raw, p.ExpiresAt)
}

// Confirm records a previewed transaction.
func (u *Transactions) Confirm(ctx context.Context, token string) (int64, bool, error) {
	raw, err := u.pending.Consume(ctx, token, actionTx)
	if err != nil {
		return 0, false, err
	}
	var p pendingTx
	if err := json.Unmarshal(raw, &p); err != nil {
		return 0, false, err
	}
	return u.Create(ctx, p.Tx)
}

// checkAccounts rejects unknown codes at preview time rather than at confirm.
func (u *Transactions) checkAccounts(ctx context.Context, ps []domain.Posting) error {
	accts, err := u.accounts.List(ctx)
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(accts))
	for _, a := range accts {
		known[a.Code] = true
	}
	for _, p := range ps {
		if !known[p.AccountCode] {
			return fmt.Errorf("%w: %s", domain.ErrUnknownAccount, p.AccountCode)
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
