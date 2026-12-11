package bankmail

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/nimanizky/morgan/internal/core/domain"
)

// Jenius parses credit card notifications from jenius_noreply@smbci.com: card
// and QRIS charges, and cancellations. Other Jenius emails go to review.
type Jenius struct{}

func (Jenius) Name() string { return "jenius" }

func (Jenius) Match(m domain.Message) bool {
	return senderDomainIs(m.From, "smbci.com", "jenius.com", "btpn.com")
}

var (
	jnMerchant = regexp.MustCompile(`(?im)^\s*Merchant\s*:\s*(.+)$`)
	jnDate     = regexp.MustCompile(`(?im)^\s*Transaction date & time\s*:\s*(.+)$`)
	jnTotal    = regexp.MustCompile(`(?im)^\s*Total\s*:\s*(.+)$`)
)

func (Jenius) Parse(m domain.Message) (domain.Parsed, error) {
	subj := strings.ToLower(m.Subject)
	charge := strings.Contains(subj, "credit card transaction notification") ||
		strings.Contains(subj, "credit card qris transaction notification")
	cancelled := strings.Contains(subj, "transaction has been cancelled")
	if !charge && !cancelled {
		return domain.Parsed{}, fmt.Errorf("%w: no jenius template for subject %q", domain.ErrNeedsReview, m.Subject)
	}
	body := m.Body()

	// ParseRupiah only accepts IDR, so a foreign-currency charge goes to review.
	amount, err := domain.ParseRupiah(field(jnTotal, body))
	if err != nil {
		return domain.Parsed{}, fmt.Errorf("%w: total: %v", domain.ErrNeedsReview, err)
	}
	// Card emails say "11 DEC 2026 11:09:34 WIB", QRIS ones "06/12/2026 12:31:31".
	date := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(field(jnDate, body)), "WIB"))
	at, err := time.ParseInLocation("2 Jan 2006 15:04:05", date, jakarta)
	if err != nil {
		at, err = time.ParseInLocation("02/01/2006 15:04:05", date, jakarta)
	}
	if err != nil {
		return domain.Parsed{}, fmt.Errorf("%w: transaction date: %v", domain.ErrNeedsReview, err)
	}
	if cancelled {
		return domain.Parsed{Reversal: &domain.Reversal{Account: "jenius-cc", Amount: amount, OccurredAt: at}}, nil
	}
	merchant := strings.Join(strings.Fields(field(jnMerchant, body)), " ")
	if merchant == "" {
		return domain.Parsed{}, fmt.Errorf("%w: merchant missing", domain.ErrNeedsReview)
	}
	return domain.Parsed{Payment: &domain.Payment{
		Account: "jenius-cc", Direction: domain.Out, Amount: amount, Merchant: merchant, OccurredAt: at,
	}}, nil
}
