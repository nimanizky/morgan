package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nimanizky/morgan/internal/ledger"
)

// Pipeline stores raw messages, runs the matching parser and writes the
// result to the ledger.
type Pipeline struct {
	pool    *pgxpool.Pool
	ledger  *ledger.Store
	parsers []Parser
	log     *slog.Logger
}

func NewPipeline(pool *pgxpool.Pool, l *ledger.Store, parsers []Parser, log *slog.Logger) *Pipeline {
	return &Pipeline{pool: pool, ledger: l, parsers: parsers, log: log}
}

// Run fetches once and processes everything it got.
func (p *Pipeline) Run(ctx context.Context, f Fetcher) (Stats, error) {
	var st Stats
	msgs, err := f.Fetch(ctx)
	if err != nil {
		return st, fmt.Errorf("fetch: %w", err)
	}
	for _, m := range msgs {
		status, err := p.Process(ctx, m)
		if err != nil {
			p.log.Error("process message", "id", m.ExternalID, "from", m.From, "err", err)
			st.Errors++
			continue
		}
		st.add(status)
		if status != "parsed" && status != "ignored" && status != "duplicate" {
			continue // leave it so a later run retries it
		}
		if err := f.MarkProcessed(ctx, m); err != nil {
			p.log.Warn("mark processed", "id", m.ExternalID, "err", err)
		}
	}
	return st, nil
}

type Stats struct {
	Parsed, Ignored, Unknown, NeedsReview, Failed, Duplicate, Errors int
}

func (s *Stats) add(status string) {
	switch status {
	case "parsed":
		s.Parsed++
	case "ignored":
		s.Ignored++
	case "unknown_sender":
		s.Unknown++
	case "needs_review":
		s.NeedsReview++
	case "failed":
		s.Failed++
	case "duplicate":
		s.Duplicate++
	}
}

// Process handles one message and returns the resulting parse status.
// Seeing a parsed or ignored message again is a no-op ("duplicate"); one that
// did not succeed is retried, so improved parsers can pick it up.
func (p *Pipeline) Process(ctx context.Context, m Message) (string, error) {
	var inboundID int64
	err := p.pool.QueryRow(ctx, `
		INSERT INTO inbound_messages (source, external_id, sender, subject, received_at, body_text, body_html)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (source, external_id) DO UPDATE SET subject = EXCLUDED.subject
		WHERE inbound_messages.parse_status IN ('pending', 'unknown_sender', 'needs_review', 'failed')
		RETURNING id`,
		m.Source, m.ExternalID, m.From, m.Subject, m.ReceivedAt, m.Text, m.HTML).Scan(&inboundID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "duplicate", nil
	}
	if err != nil {
		return "", fmt.Errorf("store inbound: %w", err)
	}

	if m.Unverified {
		return p.setStatus(ctx, inboundID, "needs_review", "", fmt.Errorf("%w: sender not verified (no DMARC pass)", ErrNeedsReview))
	}
	parser := p.find(Unforward(m))
	if parser == nil {
		return p.setStatus(ctx, inboundID, "unknown_sender", "", nil)
	}
	parsed, err := parser.Parse(m)
	switch {
	case errors.Is(err, ErrIgnore):
		return p.setStatus(ctx, inboundID, "ignored", parser.Name(), nil)
	case errors.Is(err, ErrNeedsReview):
		return p.setStatus(ctx, inboundID, "needs_review", parser.Name(), err)
	case err != nil:
		return p.setStatus(ctx, inboundID, "failed", parser.Name(), err)
	}

	switch {
	case parsed.Payment != nil:
		err = p.writePayment(ctx, inboundID, m, *parsed.Payment)
	case parsed.Order != nil:
		err = p.writeOrder(ctx, inboundID, *parsed.Order)
	case parsed.CardStatement != nil:
		err = p.writeCardStatement(ctx, *parsed.CardStatement)
	case parsed.Reversal != nil:
		err = p.writeReversal(ctx, *parsed.Reversal)
	default:
		return p.setStatus(ctx, inboundID, "ignored", parser.Name(), nil)
	}
	if errors.Is(err, ErrNeedsReview) {
		return p.setStatus(ctx, inboundID, "needs_review", parser.Name(), err)
	}
	if err != nil {
		return p.setStatus(ctx, inboundID, "failed", parser.Name(), err)
	}
	return p.setStatus(ctx, inboundID, "parsed", parser.Name(), nil)
}

func (p *Pipeline) find(m Message) Parser {
	for _, ps := range p.parsers {
		if ps.Match(m) {
			return ps
		}
	}
	return nil
}

func (p *Pipeline) setStatus(ctx context.Context, id int64, status, parser string, perr error) (string, error) {
	var msg *string
	if perr != nil {
		s := perr.Error()
		msg = &s
	}
	_, err := p.pool.Exec(ctx,
		`UPDATE inbound_messages SET parse_status = $2, parser = NULLIF($3, ''), parse_error = $4 WHERE id = $1`,
		id, status, parser, msg)
	return status, err
}

func (p *Pipeline) writePayment(ctx context.Context, inboundID int64, m Message, pay Payment) error {
	if pay.Amount <= 0 {
		return fmt.Errorf("amount must be positive, got %d", pay.Amount)
	}
	occurred := pay.OccurredAt
	if occurred.IsZero() {
		occurred = m.ReceivedAt
	}
	desc := pay.Description
	if desc == "" {
		desc = pay.Merchant
	}
	if desc == "" {
		desc = m.Subject
	}

	nt := ledger.NewTransaction{
		OccurredAt:       occurred,
		Description:      desc,
		Merchant:         pay.Merchant,
		Source:           "email",
		ExternalRef:      pay.Ref,
		InboundMessageID: &inboundID,
		IdempotencyKey:   fmt.Sprintf("email:%s:%s", m.Source, m.ExternalID),
	}
	if pay.Counterparty != "" {
		// Transfer between your own accounts. Both sides often send an email
		// (Jago "transfer out" + GoPay "top up received"): if the other side
		// already recorded it, attach to that one instead of double counting.
		from, to := pay.Account, pay.Counterparty
		if pay.Direction == In {
			from, to = to, from
		}
		existing, err := p.claimTransferSide(ctx, from, to, pay.Account, pay.Amount, occurred)
		if err != nil {
			return err
		}
		if existing != 0 {
			p.log.Info("transfer already recorded from the other side", "transaction", existing, "inbound", inboundID)
			return nil
		}
		nt.Kind = "transfer"
		if isLiability(to) {
			nt.Kind = "cc_payment"
		}
		nt.Postings = []ledger.Posting{
			{AccountCode: from, Amount: -pay.Amount},
			{AccountCode: to, Amount: pay.Amount},
		}
		for i := range nt.Postings {
			if nt.Postings[i].AccountCode == pay.Account {
				nt.Postings[i].Memo = emailSeen
			}
		}
	} else if pay.Direction == In {
		nt.Kind = "income"
		nt.Postings = []ledger.Posting{
			{AccountCode: pay.Account, Amount: pay.Amount},
			{AccountCode: "income:other", Amount: -pay.Amount},
		}
	} else {
		nt.Kind = "expense"
		nt.Category = "uncategorized"
		nt.Postings = []ledger.Posting{
			{AccountCode: pay.Account, Amount: -pay.Amount},
			{AccountCode: "expense:uncategorized", Amount: pay.Amount},
		}
	}
	if _, _, err := p.ledger.CreateTransaction(ctx, nt); err != nil {
		return err
	}
	if nt.Kind != "expense" {
		return nil
	}
	return p.matchWaitingOrders(ctx, pay.Amount)
}

// matchWaitingOrders retries orders that arrived before their charge did.
func (p *Pipeline) matchWaitingOrders(ctx context.Context, total int64) error {
	rows, err := p.pool.Query(ctx,
		`SELECT id FROM merchant_orders WHERE match_status = 'unmatched' AND total = $1`, total)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := p.MatchOrder(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// isLiability is a cheap check on the code naming convention; the DB is the
// source of truth for account kinds.
func isLiability(code string) bool { return strings.HasSuffix(code, "-cc") }

// emailSeen marks the posting whose account has already sent its email.
const emailSeen = "email"

// claimTransferSide looks for an existing transfer of the same amount between
// the same two accounts, within a day, that has no email from `side` yet. If
// found it marks that side as seen and returns the id. Two real top ups of the
// same amount on the same day therefore stay two transactions.
func (p *Pipeline) claimTransferSide(ctx context.Context, from, to, side string, amount int64, around time.Time) (int64, error) {
	var id int64
	err := p.pool.QueryRow(ctx, `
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

// writeOrder stores a merchant order and, when exactly one charge of the same
// amount happened within two days, suggests it as the match. The order is
// shown as detail on that transaction; it never adds money movement itself.
func (p *Pipeline) writeOrder(ctx context.Context, inboundID int64, o Order) error {
	items, _ := json.Marshal(o.Items)
	var orderID int64
	err := p.pool.QueryRow(ctx, `
		INSERT INTO merchant_orders (merchant, order_ref, ordered_at, total, payment_hint, items, inbound_message_id)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6, $7)
		ON CONFLICT (merchant, order_ref) DO NOTHING RETURNING id`,
		o.Merchant, o.OrderRef, o.OrderedAt, o.Total, o.PaymentHint, items, inboundID).Scan(&orderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return p.MatchOrder(ctx, orderID)
}

// MatchOrder (re)tries to link an unmatched order to its charge. It runs when
// the order arrives and again when a charge arrives, since the bank email can
// come after the Shopee one.
func (p *Pipeline) MatchOrder(ctx context.Context, orderID int64) error {
	rows, err := p.pool.Query(ctx, `
		SELECT t.id FROM merchant_orders o
		JOIN transactions t ON t.kind = 'expense' AND t.status <> 'void'
		  AND t.occurred_at BETWEEN o.ordered_at - interval '2 days' AND o.ordered_at + interval '2 days'
		JOIN postings pe ON pe.transaction_id = t.id AND pe.amount = o.total
		JOIN accounts ae ON ae.id = pe.account_id AND ae.kind = 'expense'
		WHERE o.id = $1 AND o.match_status = 'unmatched'
		  AND NOT EXISTS (SELECT 1 FROM merchant_orders o2 WHERE o2.matched_transaction_id = t.id)
		LIMIT 2`, orderID)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(ids) != 1 {
		return err // 0 = nothing yet, 2 = ambiguous: leave for review
	}
	_, err = p.pool.Exec(ctx,
		`UPDATE merchant_orders SET matched_transaction_id = $2, match_status = 'suggested' WHERE id = $1`,
		orderID, ids[0])
	return err
}

func (p *Pipeline) writeCardStatement(ctx context.Context, s CardStatement) error {
	tag, err := p.pool.Exec(ctx, `
		INSERT INTO credit_card_statements (account_id, period_start, period_end, due_date, amount_due, minimum_due)
		SELECT a.id, ($2::date - interval '1 month' + interval '1 day')::date, $2, $3, $4, NULLIF($5, 0)
		FROM accounts a WHERE a.code = $1
		ON CONFLICT (account_id, period_end) DO UPDATE
		SET due_date = EXCLUDED.due_date, amount_due = EXCLUDED.amount_due, minimum_due = EXCLUDED.minimum_due`,
		s.Account, s.PeriodEnd, s.DueDate, s.AmountDue, s.MinimumDue)
	if err == nil && tag.RowsAffected() == 0 {
		return fmt.Errorf("unknown card account %q", s.Account)
	}
	return err
}

// writeReversal voids the charge a cancellation email refers to. A charge at
// exactly that time wins; otherwise there must be exactly one charge of that
// amount in the week before, or the email goes to review.
func (p *Pipeline) writeReversal(ctx context.Context, r Reversal) error {
	rows, err := p.pool.Query(ctx, `
		SELECT t.id, t.occurred_at = $3 FROM transactions t
		JOIN postings ps ON ps.transaction_id = t.id AND ps.amount = -$2::bigint
		JOIN accounts a ON a.id = ps.account_id AND a.code = $1
		WHERE t.kind = 'expense' AND t.status <> 'void'
		  AND t.occurred_at BETWEEN $3::timestamptz - interval '7 days' AND $3::timestamptz + interval '1 minute'
		ORDER BY (t.occurred_at = $3) DESC`, r.Account, r.Amount, r.OccurredAt)
	if err != nil {
		return err
	}
	type match struct {
		ID    int64
		Exact bool
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[match])
	if err != nil {
		return err
	}
	if len(found) == 0 || (len(found) > 1 && !found[0].Exact) {
		return fmt.Errorf("%w: reversal of Rp%d matches %d charges", ErrNeedsReview, r.Amount, len(found))
	}
	_, err = p.pool.Exec(ctx, `
		WITH voided AS (
			UPDATE transactions SET status = 'void', updated_at = now() WHERE id = $1 RETURNING id
		)
		INSERT INTO sync_outbox (entity, entity_id, op) SELECT 'transaction', id, 'delete' FROM voided`, found[0].ID)
	return err
}
