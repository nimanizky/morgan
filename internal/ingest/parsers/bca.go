package parsers

import (
	"fmt"
	"strings"

	"github.com/nimanizky/morgan/internal/ingest"
)

// BCA parses BCA credit card notifications. All cards under one customer
// number share the bca-cc account.
type BCA struct{}

func (BCA) Name() string                { return "bca" }
func (BCA) Match(m ingest.Message) bool { return senderDomainIs(m.From, "bca.co.id", "klikbca.com") }

func (BCA) Parse(m ingest.Message) (ingest.Parsed, error) {
	subj := strings.ToLower(m.Subject)
	charge := strings.Contains(subj, "credit card transaction notification")
	reversal := strings.Contains(subj, "credit card reversal")
	if !charge && !reversal {
		// Includes the monthly e-statement (a password-protected PDF).
		return ingest.Parsed{}, fmt.Errorf("%w: no bca template for subject %q", ingest.ErrNeedsReview, m.Subject)
	}
	body := m.Body()
	amount, err := ingest.ParseRupiah(after(body, "Sejumlah"))
	if err != nil {
		return ingest.Parsed{}, fmt.Errorf("%w: amount: %v", ingest.ErrNeedsReview, err)
	}
	at, err := parseWIB("02-01-2006 15:04:05", after(body, "Pada Tanggal"))
	if err != nil {
		return ingest.Parsed{}, fmt.Errorf("%w: %v", ingest.ErrNeedsReview, err)
	}
	if reversal {
		return ingest.Parsed{Reversal: &ingest.Reversal{Account: "bca-cc", Amount: amount, OccurredAt: at}}, nil
	}
	merchant := after(body, "Merchant / ATM")
	if merchant == "" {
		return ingest.Parsed{}, fmt.Errorf("%w: merchant missing", ingest.ErrNeedsReview)
	}
	return ingest.Parsed{Payment: &ingest.Payment{
		Account: "bca-cc", Direction: ingest.Out, Amount: amount, Merchant: merchant, OccurredAt: at,
	}}, nil
}
