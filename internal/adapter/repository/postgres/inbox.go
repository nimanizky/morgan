package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nimanizky/morgan/internal/core/domain"
)

// Inbox stores raw emails.
type Inbox struct{ pool *pgxpool.Pool }

func NewInbox(pool *pgxpool.Pool) *Inbox { return &Inbox{pool} }

// Store implements port.InboxRepository.
func (s *Inbox) Store(ctx context.Context, m domain.Message) (int64, bool, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `
		INSERT INTO inbound_messages (source, external_id, sender, subject, received_at, body_text, body_html)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (source, external_id) DO UPDATE SET subject = EXCLUDED.subject
		WHERE inbound_messages.parse_status IN ('pending', 'unknown_sender', 'needs_review', 'failed')
		RETURNING id`,
		m.Source, m.ExternalID, m.From, m.Subject, m.ReceivedAt, m.Text, m.HTML).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}

// SetStatus records how parsing went.
func (s *Inbox) SetStatus(ctx context.Context, id int64, status, parser string, parseErr error) error {
	var msg *string
	if parseErr != nil {
		m := parseErr.Error()
		msg = &m
	}
	_, err := s.pool.Exec(ctx,
		`UPDATE inbound_messages SET parse_status = $2, parser = NULLIF($3, ''), parse_error = $4 WHERE id = $1`,
		id, status, parser, msg)
	return err
}
