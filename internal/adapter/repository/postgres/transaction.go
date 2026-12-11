package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nimanizky/morgan/internal/core/domain"
	"github.com/nimanizky/morgan/internal/core/port"
)

// Transactions stores transactions and their postings.
type Transactions struct{ pool *pgxpool.Pool }

func NewTransactions(pool *pgxpool.Pool) *Transactions { return &Transactions{pool} }

// Create implements port.TransactionRepository.
func (s *Transactions) Create(ctx context.Context, t domain.NewTransaction) (id int64, created bool, err error) {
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
				return 0, false, fmt.Errorf("%w: %s", domain.ErrUnknownAccount, p.AccountCode)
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

func (s *Transactions) List(ctx context.Context, f domain.TransactionFilter) ([]domain.Transaction, error) {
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
	txs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Transaction, error) {
		var t domain.Transaction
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
		var p domain.Posting
		if err := prow.Scan(&txID, &p.AccountCode, &p.Amount, &p.Memo); err != nil {
			return nil, err
		}
		i := idx[txID]
		txs[i].Postings = append(txs[i].Postings, p)
	}
	return txs, prow.Err()
}

// ClaimTransferSide looks for an existing transfer of the same amount between
// the same two accounts, within a day, that has no email from `side` yet. If
// found it marks that side as seen and returns the id. Two real top ups of the
// same amount on the same day therefore stay two transactions.
func (s *Transactions) ClaimTransferSide(ctx context.Context, from, to, side string, amount int64, around time.Time) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `
		WITH match AS (
			SELECT t.id AS tx_id, ps.id AS posting_id FROM transactions t
			JOIN postings pf ON pf.transaction_id = t.id AND pf.amount = -$4::bigint
			JOIN accounts af ON af.id = pf.account_id AND af.code = $1
			JOIN postings pt ON pt.transaction_id = t.id AND pt.amount = $4::bigint
			JOIN accounts at ON at.id = pt.account_id AND at.code = $2
			JOIN postings ps ON ps.transaction_id = t.id
			JOIN accounts asd ON asd.id = ps.account_id AND asd.code = $3
			WHERE t.kind IN ('transfer', 'cc_payment') AND t.status <> 'void'
			  AND ps.memo IS DISTINCT FROM 'email'
			  AND t.occurred_at BETWEEN $5::timestamptz - interval '1 day' AND $5::timestamptz + interval '1 day'
			ORDER BY abs(extract(epoch FROM t.occurred_at - $5::timestamptz)) LIMIT 1
		), claimed AS (
			UPDATE postings SET memo = 'email' WHERE id IN (SELECT posting_id FROM match)
		)
		SELECT tx_id FROM match`,
		from, to, side, amount, around).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// ChargesToReverse implements port.TransactionRepository.
func (s *Transactions) ChargesToReverse(ctx context.Context, account string, amount int64, at time.Time) ([]port.Charge, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT t.id, t.occurred_at = $3 FROM transactions t
		JOIN postings ps ON ps.transaction_id = t.id AND ps.amount = -$2::bigint
		JOIN accounts a ON a.id = ps.account_id AND a.code = $1
		WHERE t.kind = 'expense' AND t.status <> 'void'
		  AND t.occurred_at BETWEEN $3::timestamptz - interval '7 days' AND $3::timestamptz + interval '1 minute'
		ORDER BY (t.occurred_at = $3) DESC`, account, amount, at)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[port.Charge])
}

// Void marks a transaction as cancelled.
func (s *Transactions) Void(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `
		WITH voided AS (
			UPDATE transactions SET status = 'void', updated_at = now() WHERE id = $1 RETURNING id
		)
		INSERT INTO sync_outbox (entity, entity_id, op) SELECT 'transaction', id, 'delete' FROM voided`, id)
	return err
}
