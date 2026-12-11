package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nimanizky/morgan/internal/core/domain"
	"github.com/nimanizky/morgan/internal/core/port"
)

// Accounts reads accounts and balances.
type Accounts struct{ pool *pgxpool.Pool }

func NewAccounts(pool *pgxpool.Pool) *Accounts { return &Accounts{pool} }

func (s *Accounts) List(ctx context.Context, kinds ...domain.AccountKind) ([]domain.Account, error) {
	q := `SELECT id, code, name, kind, COALESCE(institution, ''), currency
	      FROM accounts WHERE archived_at IS NULL`
	args := []any{}
	if len(kinds) > 0 {
		ks := make([]string, len(kinds))
		for i, k := range kinds {
			ks[i] = string(k)
		}
		q += ` AND kind = ANY($1)`
		args = append(args, ks)
	}
	q += ` ORDER BY kind, code`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Account, error) {
		var a domain.Account
		err := r.Scan(&a.ID, &a.Code, &a.Name, &a.Kind, &a.Institution, &a.Currency)
		return a, err
	})
}

// BalanceAt is the sum of non-void postings for an account up to and including t.
func (s *Accounts) BalanceAt(ctx context.Context, accountID int64, t *time.Time) (int64, error) {
	var b int64
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(p.amount), 0) FROM postings p JOIN transactions t ON t.id = p.transaction_id
		WHERE p.account_id = $1 AND t.status <> 'void' AND ($2::timestamptz IS NULL OR t.occurred_at <= $2)`,
		accountID, t).Scan(&b)
	return b, err
}

// LastBalanceCheck implements port.AccountRepository.
func (s *Accounts) LastBalanceCheck(ctx context.Context, accountID int64) (*port.BalanceCheck, error) {
	var c port.BalanceCheck
	err := s.pool.QueryRow(ctx, `
		SELECT as_of, balance, source FROM balance_assertions
		WHERE account_id = $1 ORDER BY as_of DESC, id DESC LIMIT 1`, accountID).Scan(&c.AsOf, &c.Balance, &c.Source)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// AddBalanceCheck implements port.AccountRepository.
func (s *Accounts) AddBalanceCheck(ctx context.Context, accountCode string, c port.BalanceCheck) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `
		INSERT INTO balance_assertions (account_id, as_of, balance, source, note)
		SELECT id, $2, $3, $4, NULLIF($5, '') FROM accounts WHERE code = $1
		RETURNING id`, accountCode, c.AsOf, c.Balance, c.Source, c.Note).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%w: %s", domain.ErrUnknownAccount, accountCode)
	}
	return id, err
}
