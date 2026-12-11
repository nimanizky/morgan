package ledger

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrTokenInvalid = errors.New("confirmation token is unknown, expired or already used")

// SavePending stores a previewed write and returns the token that confirms it.
// Tokens live in Postgres so a restart between preview and confirm is fine.
func (s *Store) SavePending(ctx context.Context, action string, payload any, ttl time.Duration) (string, time.Time, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", time.Time{}, err
	}
	token := hex.EncodeToString(b)
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", time.Time{}, err
	}
	exp := time.Now().Add(ttl)
	_, err = s.pool.Exec(ctx,
		`INSERT INTO pending_actions (token, action, payload, expires_at) VALUES ($1, $2, $3, $4)`,
		token, action, raw, exp)
	return token, exp, err
}

// ConsumePending atomically marks a token used and decodes its payload.
func (s *Store) ConsumePending(ctx context.Context, token, action string, into any) error {
	var raw []byte
	err := s.pool.QueryRow(ctx, `
		UPDATE pending_actions SET consumed_at = now()
		WHERE token = $1 AND action = $2 AND consumed_at IS NULL AND expires_at > now()
		RETURNING payload`, token, action).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTokenInvalid
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
}

// SetCreditCardProfile sets the billing cycle of a card account.
func (s *Store) SetCreditCardProfile(ctx context.Context, accountCode string, statementDay, dueOffsetDays int, limit *int64) error {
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
		return fmt.Errorf("%w: %s is not a credit card account", ErrUnknownAccount, accountCode)
	}
	return nil
}
