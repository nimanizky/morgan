package bankmail

import (
	"fmt"
	"strings"

	"github.com/nimanizky/morgan/internal/core/domain"
)

// BCA parses BCA credit card notifications. All cards under one customer
// number share the bca-cc account.
type BCA struct{}

func (BCA) Name() string                { return "bca" }
func (BCA) Match(m domain.Message) bool { return senderDomainIs(m.From, "bca.co.id", "klikbca.com") }

func (BCA) Parse(m domain.Message) (domain.Parsed, error) {
	subj := strings.ToLower(m.Subject)
	charge := strings.Contains(subj, "credit card transaction notification")
	reversal := strings.Contains(subj, "credit card reversal")
	if !charge && !reversal {
		// Includes the monthly e-statement (a password-protected PDF).
		return domain.Parsed{}, fmt.Errorf("%w: no bca template for subject %q", domain.ErrNeedsReview, m.Subject)
	}
	body := m.Body()
	amount, err := domain.ParseRupiah(after(body, "Sejumlah"))
	if err != nil {
		return domain.Parsed{}, fmt.Errorf("%w: amount: %v", domain.ErrNeedsReview, err)
	}
	at, err := parseWIB("02-01-2006 15:04:05", after(body, "Pada Tanggal"))
	if err != nil {
		return domain.Parsed{}, fmt.Errorf("%w: %v", domain.ErrNeedsReview, err)
	}
	if reversal {
		return domain.Parsed{Reversal: &domain.Reversal{Account: "bca-cc", Amount: amount, OccurredAt: at}}, nil
	}
	merchant := after(body, "Merchant / ATM")
	if merchant == "" {
		return domain.Parsed{}, fmt.Errorf("%w: merchant missing", domain.ErrNeedsReview)
	}
	return domain.Parsed{Payment: &domain.Payment{
		Account: "bca-cc", Direction: domain.Out, Amount: amount, Merchant: merchant, OccurredAt: at,
	}}, nil
}
