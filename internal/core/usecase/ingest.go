package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/nimanizky/morgan/internal/core/domain"
	"github.com/nimanizky/morgan/internal/core/port"
)

// Ingest stores raw messages, runs the matching parser and writes the result
// to the ledger. No AI in this path: a parser either understands an email
// exactly or marks it for review.
type Ingest struct {
	inbox   port.InboxRepository
	txs     port.TransactionRepository
	record  *Transactions
	orders  port.OrderRepository
	cards   port.CreditCardRepository
	parsers []port.Parser
	log     *slog.Logger
}

// IngestDeps is what NewIngest needs.
type IngestDeps struct {
	Inbox        port.InboxRepository
	Transactions port.TransactionRepository
	Record       *Transactions
	Orders       port.OrderRepository
	Cards        port.CreditCardRepository
	Parsers      []port.Parser
	Log          *slog.Logger
}

func NewIngest(d IngestDeps) *Ingest {
	return &Ingest{inbox: d.Inbox, txs: d.Transactions, record: d.Record, orders: d.Orders,
		cards: d.Cards, parsers: d.Parsers, log: d.Log}
}

// Run fetches once and processes everything it got.
func (p *Ingest) Run(ctx context.Context, f port.Fetcher) (Stats, error) {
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
func (p *Ingest) Process(ctx context.Context, m domain.Message) (string, error) {
	inboundID, fresh, err := p.inbox.Store(ctx, m)
	if err != nil {
		return "", fmt.Errorf("store inbound: %w", err)
	}
	if !fresh {
		return "duplicate", nil
	}

	if m.Unverified {
		return p.setStatus(ctx, inboundID, "needs_review", "", fmt.Errorf("%w: sender not verified (no DMARC pass)", domain.ErrNeedsReview))
	}
	parser := p.find(Unforward(m))
	if parser == nil {
		return p.setStatus(ctx, inboundID, "unknown_sender", "", nil)
	}
	parsed, err := parser.Parse(m)
	switch {
	case errors.Is(err, domain.ErrIgnore):
		return p.setStatus(ctx, inboundID, "ignored", parser.Name(), nil)
	case errors.Is(err, domain.ErrNeedsReview):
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
		err = p.cards.SaveStatement(ctx, *parsed.CardStatement)
	case parsed.Reversal != nil:
		err = p.writeReversal(ctx, *parsed.Reversal)
	default:
		return p.setStatus(ctx, inboundID, "ignored", parser.Name(), nil)
	}
	if errors.Is(err, domain.ErrNeedsReview) {
		return p.setStatus(ctx, inboundID, "needs_review", parser.Name(), err)
	}
	if err != nil {
		return p.setStatus(ctx, inboundID, "failed", parser.Name(), err)
	}
	return p.setStatus(ctx, inboundID, "parsed", parser.Name(), nil)
}

func (p *Ingest) find(m domain.Message) port.Parser {
	for _, ps := range p.parsers {
		if ps.Match(m) {
			return ps
		}
	}
	return nil
}

func (p *Ingest) setStatus(ctx context.Context, id int64, status, parser string, perr error) (string, error) {
	return status, p.inbox.SetStatus(ctx, id, status, parser, perr)
}

func (p *Ingest) writePayment(ctx context.Context, inboundID int64, m domain.Message, pay domain.Payment) error {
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

	nt := domain.NewTransaction{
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
		if pay.Direction == domain.In {
			from, to = to, from
		}
		existing, err := p.txs.ClaimTransferSide(ctx, from, to, pay.Account, pay.Amount, occurred)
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
		nt.Postings = []domain.Posting{
			{AccountCode: from, Amount: -pay.Amount},
			{AccountCode: to, Amount: pay.Amount},
		}
		for i := range nt.Postings {
			if nt.Postings[i].AccountCode == pay.Account {
				nt.Postings[i].Memo = emailSeen
			}
		}
	} else if pay.Direction == domain.In {
		nt.Kind = "income"
		nt.Postings = []domain.Posting{
			{AccountCode: pay.Account, Amount: pay.Amount},
			{AccountCode: "income:other", Amount: -pay.Amount},
		}
	} else {
		nt.Kind = "expense"
		nt.Category = "uncategorized"
		nt.Postings = []domain.Posting{
			{AccountCode: pay.Account, Amount: -pay.Amount},
			{AccountCode: "expense:uncategorized", Amount: pay.Amount},
		}
	}
	if _, _, err := p.record.Create(ctx, nt); err != nil {
		return err
	}
	if nt.Kind != "expense" {
		return nil
	}
	return p.matchWaitingOrders(ctx, pay.Amount)
}

// matchWaitingOrders retries orders that arrived before their charge did.
func (p *Ingest) matchWaitingOrders(ctx context.Context, total int64) error {
	ids, err := p.orders.UnmatchedByTotal(ctx, total)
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

// writeOrder stores a merchant order and tries to match it. The order is shown
// as detail on that transaction; it never adds money movement itself.
func (p *Ingest) writeOrder(ctx context.Context, inboundID int64, o domain.Order) error {
	id, added, err := p.orders.Add(ctx, inboundID, o)
	if err != nil || !added {
		return err
	}
	return p.MatchOrder(ctx, id)
}

// MatchOrder (re)tries to link an unmatched order to its charge: exactly one
// charge of the same amount within two days is suggested. It runs when the
// order arrives and again when a charge arrives, since the bank email can come
// after the Shopee one.
func (p *Ingest) MatchOrder(ctx context.Context, orderID int64) error {
	ids, err := p.orders.Candidates(ctx, orderID)
	if err != nil || len(ids) != 1 {
		return err // 0 = nothing yet, 2 = ambiguous: leave for review
	}
	return p.orders.SuggestMatch(ctx, orderID, ids[0])
}

// writeReversal voids the charge a cancellation email refers to. A charge at
// exactly that time wins; otherwise there must be exactly one charge of that
// amount in the week before, or the email goes to review.
func (p *Ingest) writeReversal(ctx context.Context, r domain.Reversal) error {
	found, err := p.txs.ChargesToReverse(ctx, r.Account, r.Amount, r.OccurredAt)
	if err != nil {
		return err
	}
	if len(found) == 0 || (len(found) > 1 && !found[0].Exact) {
		return fmt.Errorf("%w: reversal of Rp%d matches %d charges", domain.ErrNeedsReview, r.Amount, len(found))
	}
	return p.txs.Void(ctx, found[0].ID)
}

var fwdFromRe = regexp.MustCompile(`(?is)-{5,}\s*Forwarded message\s*-{5,}.*?From:[^\n]*?([A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,})`)

// Unforward handles emails forwarded by hand into the finance inbox (Gmail
// "Forward" puts your own address in From). If the body contains a Gmail
// forwarded-message block, the original sender is used for parser matching.
// Auto-forward filters keep the original From and need none of this.
func Unforward(m domain.Message) domain.Message {
	if sm := fwdFromRe.FindStringSubmatch(m.Body()); sm != nil {
		m.From = strings.ToLower(sm[1])
	}
	return m
}
