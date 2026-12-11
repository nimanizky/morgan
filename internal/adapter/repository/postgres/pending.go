package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nimanizky/morgan/internal/core/domain"
)

// Pending stores previewed writes, so a restart between preview and confirm is
// fine.
type Pending struct{ pool *pgxpool.Pool }

func NewPending(pool *pgxpool.Pool) *Pending { return &Pending{pool} }

// Save implements port.PendingRepository.
func (s *Pending) Save(ctx context.Context, token, action string, payload []byte, expiresAt time.Time) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO pending_actions (token, action, payload, expires_at) VALUES ($1, $2, $3, $4)`,
		token, action, payload, expiresAt)
	return err
}

// Consume atomically marks a token used and returns its payload.
func (s *Pending) Consume(ctx context.Context, token, action string) ([]byte, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `
		UPDATE pending_actions SET consumed_at = now()
		WHERE token = $1 AND action = $2 AND consumed_at IS NULL AND expires_at > now()
		RETURNING payload`, token, action).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrTokenInvalid
	}
	return raw, err
}
