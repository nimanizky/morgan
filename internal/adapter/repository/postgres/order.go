package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nimanizky/morgan/internal/core/domain"
)

// Orders stores merchant order emails.
type Orders struct{ pool *pgxpool.Pool }

func NewOrders(pool *pgxpool.Pool) *Orders { return &Orders{pool} }

// Add implements port.OrderRepository.
func (s *Orders) Add(ctx context.Context, inboundID int64, o domain.Order) (int64, bool, error) {
	items, _ := json.Marshal(o.Items)
	var orderID int64
	err := s.pool.QueryRow(ctx, `
		INSERT INTO merchant_orders (merchant, order_ref, ordered_at, total, payment_hint, items, inbound_message_id)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6, $7)
		ON CONFLICT (merchant, order_ref) DO NOTHING RETURNING id`,
		o.Merchant, o.OrderRef, o.OrderedAt, o.Total, o.PaymentHint, items, inboundID).Scan(&orderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return orderID, err == nil, err
}

// UnmatchedByTotal implements port.OrderRepository.
func (s *Orders) UnmatchedByTotal(ctx context.Context, total int64) ([]int64, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id FROM merchant_orders WHERE match_status = 'unmatched' AND total = $1`, total)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// Candidates implements port.OrderRepository.
func (s *Orders) Candidates(ctx context.Context, orderID int64) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT t.id FROM merchant_orders o
		JOIN transactions t ON t.kind = 'expense' AND t.status <> 'void'
		  AND t.occurred_at BETWEEN o.ordered_at - interval '2 days' AND o.ordered_at + interval '2 days'
		JOIN postings pe ON pe.transaction_id = t.id AND pe.amount = o.total
		JOIN accounts ae ON ae.id = pe.account_id AND ae.kind = 'expense'
		WHERE o.id = $1 AND o.match_status = 'unmatched'
		  AND NOT EXISTS (SELECT 1 FROM merchant_orders o2 WHERE o2.matched_transaction_id = t.id)
		LIMIT 2`, orderID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// SuggestMatch implements port.OrderRepository.
func (s *Orders) SuggestMatch(ctx context.Context, orderID, transactionID int64) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE merchant_orders SET matched_transaction_id = $2, match_status = 'suggested' WHERE id = $1`,
		orderID, transactionID)
	return err
}
