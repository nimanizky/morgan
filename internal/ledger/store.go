package ledger

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store is the Postgres-backed ledger.
type Store struct {
	pool *pgxpool.Pool
	loc  *time.Location
}

func NewStore(pool *pgxpool.Pool, loc *time.Location) *Store {
	return &Store{pool: pool, loc: loc}
}

func (s *Store) ListAccounts(ctx context.Context, kinds ...AccountKind) ([]Account, error) {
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
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Account, error) {
		var a Account
		err := r.Scan(&a.ID, &a.Code, &a.Name, &a.Kind, &a.Institution, &a.Currency)
		return a, err
	})
}

// CreateTransaction inserts a balanced transaction. If IdempotencyKey is set
// and already used, it returns the existing id and created=false.
func (s *Store) CreateTransaction(ctx context.Context, t NewTransaction) (id int64, created bool, err error) {
	if err := t.Validate(); err != nil {
		return 0, false, err
	}
	if t.Status == "" {
		t.Status = "confirmed"
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)

	if t.IdempotencyKey != "" {
		err := tx.QueryRow(ctx, `SELECT id FROM transactions WHERE idempotency_key = $1`, t.IdempotencyKey).Scan(&id)
		if err == nil {
			return id, false, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, false, err
		}
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO transactions (occurred_at, description, merchant, category, kind, source, status,
		                          external_ref, inbound_message_id, idempotency_key, note)
		VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), $5, $6, $7, NULLIF($8, ''), $9, NULLIF($10, ''), NULLIF($11, ''))
		RETURNING id`,
		t.OccurredAt, t.Description, t.Merchant, t.Category, t.Kind, t.Source, t.Status,
		t.ExternalRef, t.InboundMessageID, t.IdempotencyKey, t.Note,
	).Scan(&id)
	if err != nil {
		return 0, false, fmt.Errorf("insert transaction: %w", err)
	}

	for _, p := range t.Postings {
		var accountID int64
		if err := tx.QueryRow(ctx, `SELECT id FROM accounts WHERE code = $1`, p.AccountCode).Scan(&accountID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return 0, false, fmt.Errorf("%w: %s", ErrUnknownAccount, p.AccountCode)
			}
			return 0, false, err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO postings (transaction_id, account_id, amount, memo) VALUES ($1, $2, $3, NULLIF($4, ''))`,
			id, accountID, p.Amount, p.Memo); err != nil {
			return 0, false, fmt.Errorf("insert posting: %w", err)
		}
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO sync_outbox (entity, entity_id, op) VALUES ('transaction', $1, 'upsert')`, id); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit: %w", err)
	}
	return id, true, nil
}

type TransactionFilter struct {
	AccountCode string
	From, To    *time.Time
	Search      string
	Limit       int
}

func (s *Store) ListTransactions(ctx context.Context, f TransactionFilter) ([]Transaction, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 50
	}
	where := []string{"t.status <> 'void'"}
	args := []any{}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if f.AccountCode != "" {
		where = append(where, `EXISTS (SELECT 1 FROM postings p JOIN accounts a ON a.id = p.account_id
		                               WHERE p.transaction_id = t.id AND a.code = `+arg(f.AccountCode)+`)`)
	}
	if f.From != nil {
		where = append(where, "t.occurred_at >= "+arg(*f.From))
	}
	if f.To != nil {
		where = append(where, "t.occurred_at < "+arg(*f.To))
	}
	if f.Search != "" {
		p := arg("%" + f.Search + "%")
		where = append(where, "(t.description ILIKE "+p+" OR t.merchant ILIKE "+p+")")
	}
	q := `SELECT t.id, t.occurred_at, t.description, COALESCE(t.merchant, ''), COALESCE(t.category, ''),
	             t.kind, t.source, t.status, COALESCE(t.external_ref, '')
	      FROM transactions t WHERE ` + strings.Join(where, " AND ") +
		` ORDER BY t.occurred_at DESC, t.id DESC LIMIT ` + arg(f.Limit)

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	txs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Transaction, error) {
		var t Transaction
		err := r.Scan(&t.ID, &t.OccurredAt, &t.Description, &t.Merchant, &t.Category,
			&t.Kind, &t.Source, &t.Status, &t.ExternalRef)
		return t, err
	})
	if err != nil || len(txs) == 0 {
		return txs, err
	}

	ids := make([]int64, len(txs))
	idx := make(map[int64]int, len(txs))
	for i, t := range txs {
		ids[i] = t.ID
		idx[t.ID] = i
	}
	prow, err := s.pool.Query(ctx, `
		SELECT p.transaction_id, a.code, p.amount, COALESCE(p.memo, '')
		FROM postings p JOIN accounts a ON a.id = p.account_id
		WHERE p.transaction_id = ANY($1) ORDER BY p.id`, ids)
	if err != nil {
		return nil, err
	}
	defer prow.Close()
	for prow.Next() {
		var txID int64
		var p Posting
		if err := prow.Scan(&txID, &p.AccountCode, &p.Amount, &p.Memo); err != nil {
			return nil, err
		}
		i := idx[txID]
		txs[i].Postings = append(txs[i].Postings, p)
	}
	return txs, prow.Err()
}

// balanceAt is the sum of non-void postings for an account up to and including t.
func (s *Store) balanceAt(ctx context.Context, accountID int64, t *time.Time) (int64, error) {
	var b int64
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(p.amount), 0) FROM postings p JOIN transactions t ON t.id = p.transaction_id
		WHERE p.account_id = $1 AND t.status <> 'void' AND ($2::timestamptz IS NULL OR t.occurred_at <= $2)`,
		accountID, t).Scan(&b)
	return b, err
}

// Balances returns computed vs real balance for every asset, liability and
// investment account.
func (s *Store) Balances(ctx context.Context, now time.Time, staleAfter time.Duration) ([]Balance, error) {
	accts, err := s.ListAccounts(ctx, Asset, Liability, Investment)
	if err != nil {
		return nil, err
	}
	out := make([]Balance, 0, len(accts))
	for _, a := range accts {
		b := Balance{Account: a}
		if b.Computed, err = s.balanceAt(ctx, a.ID, nil); err != nil {
			return nil, err
		}
		var asOf time.Time
		var real int64
		var src string
		err := s.pool.QueryRow(ctx, `
			SELECT as_of, balance, source FROM balance_assertions
			WHERE account_id = $1 ORDER BY as_of DESC, id DESC LIMIT 1`, a.ID).Scan(&asOf, &real, &src)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return nil, err
		default:
			computedThen, err := s.balanceAt(ctx, a.ID, &asOf)
			if err != nil {
				return nil, err
			}
			diff := real - computedThen
			b.LastCheckAt, b.LastCheckBalance, b.LastCheckSource = &asOf, &real, src
			b.ComputedAtCheck, b.Diff = &computedThen, &diff
		}
		b.Status = balanceStatus(b.Diff, b.LastCheckAt, now, staleAfter)
		out = append(out, b)
	}
	return out, nil
}

// RecordBalanceAssertion stores a real balance seen in an e-statement,
// screenshot or typed by hand.
func (s *Store) RecordBalanceAssertion(ctx context.Context, accountCode string, asOf time.Time, balance int64, source, note string) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `
		INSERT INTO balance_assertions (account_id, as_of, balance, source, note)
		SELECT id, $2, $3, $4, NULLIF($5, '') FROM accounts WHERE code = $1
		RETURNING id`, accountCode, asOf, balance, source, note).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%w: %s", ErrUnknownAccount, accountCode)
	}
	return id, err
}

// CreditCardStatuses returns the status of every card with a profile.
func (s *Store) CreditCardStatuses(ctx context.Context, now time.Time) ([]CreditCardStatus, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.id, a.code, a.name, a.kind, COALESCE(a.institution, ''), a.currency,
		       p.statement_day, p.due_offset_days, p.credit_limit
		FROM credit_card_profiles p JOIN accounts a ON a.id = p.account_id
		WHERE a.archived_at IS NULL ORDER BY a.code`)
	if err != nil {
		return nil, err
	}
	type card struct {
		a            Account
		stmtDay, due int
		limit        *int64
	}
	cards, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (card, error) {
		var c card
		err := r.Scan(&c.a.ID, &c.a.Code, &c.a.Name, &c.a.Kind, &c.a.Institution, &c.a.Currency,
			&c.stmtDay, &c.due, &c.limit)
		return c, err
	})
	if err != nil {
		return nil, err
	}

	out := make([]CreditCardStatus, 0, len(cards))
	for _, c := range cards {
		st := CreditCardStatus{Account: c.a, CreditLimit: c.limit}
		st.Current = CycleFor(now, c.stmtDay, c.due, s.loc)
		st.LastStatement = PreviousCycle(st.Current, c.stmtDay, c.due, s.loc)

		bal, err := s.balanceAt(ctx, c.a.ID, nil)
		if err != nil {
			return nil, err
		}
		st.Outstanding = -bal

		// Net charges in the current cycle (excluding payments).
		if err := s.pool.QueryRow(ctx, `
			SELECT COALESCE(-SUM(p.amount), 0) FROM postings p JOIN transactions t ON t.id = p.transaction_id
			WHERE p.account_id = $1 AND t.status <> 'void' AND t.kind <> 'cc_payment'
			  AND t.occurred_at >= $2 AND t.occurred_at < $3`,
			c.a.ID, st.Current.Start, st.Current.End.AddDate(0, 0, 1)).Scan(&st.CurrentSpend); err != nil {
			return nil, err
		}

		// Amount due: from the bank's statement when we have it, else computed
		// as what you owed at the end of the statement date.
		var due int64
		var minDue *int64
		err = s.pool.QueryRow(ctx, `
			SELECT amount_due, minimum_due FROM credit_card_statements
			WHERE account_id = $1 AND period_end = $2 AND amount_due IS NOT NULL`,
			c.a.ID, st.LastStatement.End).Scan(&due, &minDue)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			endOfStmt := st.LastStatement.End.AddDate(0, 0, 1).Add(-time.Nanosecond)
			b, err := s.balanceAt(ctx, c.a.ID, &endOfStmt)
			if err != nil {
				return nil, err
			}
			st.AmountDue, st.AmountDueSource = max(-b, 0), "computed"
		case err != nil:
			return nil, err
		default:
			st.AmountDue, st.AmountDueSource, st.MinimumDue = due, "statement", minDue
		}

		if err := s.pool.QueryRow(ctx, `
			SELECT COALESCE(SUM(p.amount), 0) FROM postings p JOIN transactions t ON t.id = p.transaction_id
			WHERE p.account_id = $1 AND t.status <> 'void' AND t.kind = 'cc_payment' AND p.amount > 0
			  AND t.occurred_at >= $2`,
			c.a.ID, st.LastStatement.End.AddDate(0, 0, 1)).Scan(&st.PaidSinceStatement); err != nil {
			return nil, err
		}
		st.RemainingDue = max(st.AmountDue-st.PaidSinceStatement, 0)
		st.DaysUntilDue = int(st.LastStatement.DueDate.Sub(dateOf(now, s.loc)).Hours() / 24)
		out = append(out, st)
	}
	return out, nil
}

func dateOf(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}
