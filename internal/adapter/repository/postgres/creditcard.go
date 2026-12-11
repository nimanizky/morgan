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

// CreditCards stores card profiles and statements.
type CreditCards struct{ pool *pgxpool.Pool }

func NewCreditCards(pool *pgxpool.Pool) *CreditCards { return &CreditCards{pool} }

// Cards returns every active card that has a profile.
func (s *CreditCards) Cards(ctx context.Context) ([]port.Card, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.id, a.code, a.name, a.kind, COALESCE(a.institution, ''), a.currency,
		       p.statement_day, p.due_offset_days, p.credit_limit
		FROM credit_card_profiles p JOIN accounts a ON a.id = p.account_id
		WHERE a.archived_at IS NULL ORDER BY a.code`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (port.Card, error) {
		var c port.Card
		err := r.Scan(&c.Account.ID, &c.Account.Code, &c.Account.Name, &c.Account.Kind, &c.Account.Institution,
			&c.Account.Currency, &c.StatementDay, &c.DueOffsetDays, &c.CreditLimit)
		return c, err
	})
}

// NetCharges implements port.CreditCardRepository.
func (s *CreditCards) NetCharges(ctx context.Context, accountID int64, from, to time.Time) (int64, error) {
	var v int64
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(-SUM(p.amount), 0) FROM postings p JOIN transactions t ON t.id = p.transaction_id
		WHERE p.account_id = $1 AND t.status <> 'void' AND t.kind <> 'cc_payment'
		  AND t.occurred_at >= $2 AND t.occurred_at < $3`, accountID, from, to).Scan(&v)
	return v, err
}

// PaymentsSince implements port.CreditCardRepository.
func (s *CreditCards) PaymentsSince(ctx context.Context, accountID int64, from time.Time) (int64, error) {
	var v int64
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(p.amount), 0) FROM postings p JOIN transactions t ON t.id = p.transaction_id
		WHERE p.account_id = $1 AND t.status <> 'void' AND t.kind = 'cc_payment' AND p.amount > 0
		  AND t.occurred_at >= $2`, accountID, from).Scan(&v)
	return v, err
}

// AmountDue implements port.CreditCardRepository.
func (s *CreditCards) AmountDue(ctx context.Context, accountID int64, periodEnd time.Time) (int64, *int64, bool, error) {
	var due int64
	var minimum *int64
	err := s.pool.QueryRow(ctx, `
		SELECT amount_due, minimum_due FROM credit_card_statements
		WHERE account_id = $1 AND period_end = $2 AND amount_due IS NOT NULL`, accountID, periodEnd).Scan(&due, &minimum)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, false, nil
	}
	return due, minimum, err == nil, err
}

// SaveStatement stores a bill notification from the bank.
func (s *CreditCards) SaveStatement(ctx context.Context, st domain.CardStatement) error {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO credit_card_statements (account_id, period_start, period_end, due_date, amount_due, minimum_due)
		SELECT a.id, ($2::date - interval '1 month' + interval '1 day')::date, $2, $3, $4, NULLIF($5, 0)
		FROM accounts a WHERE a.code = $1
		ON CONFLICT (account_id, period_end) DO UPDATE
		SET due_date = EXCLUDED.due_date, amount_due = EXCLUDED.amount_due, minimum_due = EXCLUDED.minimum_due`,
		st.Account, st.PeriodEnd, st.DueDate, st.AmountDue, st.MinimumDue)
	if err == nil && tag.RowsAffected() == 0 {
		return fmt.Errorf("unknown card account %q", st.Account)
	}
	return err
}

// SetProfile sets the billing cycle of a card account.
func (s *CreditCards) SetProfile(ctx context.Context, accountCode string, statementDay, dueOffsetDays int, limit *int64) error {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO credit_card_profiles (account_id, statement_day, due_offset_days, credit_limit)
		SELECT id, $2, $3, $4 FROM accounts WHERE code = $1 AND kind = 'liability'
		ON CONFLICT (account_id) DO UPDATE
		SET statement_day = EXCLUDED.statement_day, due_offset_days = EXCLUDED.due_offset_days,
		    credit_limit = COALESCE(EXCLUDED.credit_limit, credit_card_profiles.credit_limit)`,
		accountCode, statementDay, dueOffsetDays, limit)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %s is not a credit card account", domain.ErrUnknownAccount, accountCode)
	}
	return nil
}
