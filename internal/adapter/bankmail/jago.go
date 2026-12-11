package bankmail

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/nimanizky/morgan/internal/core/domain"
)

// Jago parses notifications from noreply@jago.com. Amounts that move between
// your own pockets are ignored; anything ambiguous goes to review.
type Jago struct{ Owner string }

func (Jago) Name() string                { return "jago" }
func (Jago) Match(m domain.Message) bool { return senderDomainIs(m.From, "jago.com") }

var (
	jgDebit  = regexp.MustCompile(`transaksi sebesar (Rp[\d.,]+) menggunakan kartu debit Jago`)
	jgGopay  = regexp.MustCompile(`menerima (Rp[\d.,]+) dari akun Go[Pp]ay`)
	ownBanks = map[string]string{"smbc": "jenius", "btpn": "jenius", "bca": "bca", "central asia": "bca", "jago": "jago"}
)

func (j Jago) Parse(m domain.Message) (domain.Parsed, error) {
	subj, body := strings.ToLower(m.Subject), m.Body()
	pay := &domain.Payment{Account: "jago", Direction: domain.Out}
	var amount, when string

	switch {
	case strings.Contains(subj, "antar kantong"), strings.Contains(subj, "kantong lain"),
		strings.Contains(subj, "memperbarui rincian"), strings.Contains(subj, "perangkat baru"):
		return domain.Parsed{}, domain.ErrIgnore

	case strings.Contains(subj, "kartu debit jago") && strings.Contains(subj, "transaksi"):
		// The email has neither merchant nor time; the arrival time is used.
		amount = field(jgDebit, body)
		pay.Description = "Kartu debit Jago"

	case strings.Contains(subj, "dari gopay"):
		amount = field(jgGopay, body)
		pay.Direction, pay.Counterparty = domain.In, "gopay"
		pay.Description = "Terima uang dari GoPay"

	case strings.Contains(subj, "melalui gopay"):
		// GoPay is linked to Jago and draws from it directly: a purchase paid
		// by Jago, not a GoPay top up.
		amount, when = after(body, "Jumlah"), after(body, "Tanggal transaksi")
		pay.Merchant = "GoPay"

	case strings.Contains(subj, "membayar ke"):
		amount, when = after(body, "Jumlah"), after(body, "Tanggal Transaksi")
		_, pay.Merchant, _ = strings.Cut(after(body, "Ke"), " - ")

	case strings.Contains(subj, "melakukan transfer"):
		amount, when = after(body, "Jumlah"), after(body, "Tanggal transaksi")
		name := after(body, "Ke")
		if j.Owner == "" || name == "" {
			return domain.Parsed{}, fmt.Errorf("%w: cannot tell whether %q is your own account", domain.ErrNeedsReview, name)
		}
		if !strings.EqualFold(name, j.Owner) {
			pay.Merchant = name
			break
		}
		bank := ""
		lines := strings.Split(body, "\n")
		for i, l := range lines {
			if strings.TrimSpace(l) == name && i+1 < len(lines) {
				bank = strings.ToLower(lines[i+1])
				break
			}
		}
		for key, account := range ownBanks {
			if strings.Contains(bank, key) {
				pay.Counterparty = account
			}
		}
		if pay.Counterparty == "" || pay.Counterparty == "jago" {
			return domain.Parsed{}, fmt.Errorf("%w: transfer to your own account at an unknown bank", domain.ErrNeedsReview)
		}

	default:
		// Includes money in without an amount and RDN credits from Stockbit.
		return domain.Parsed{}, fmt.Errorf("%w: no jago template for subject %q", domain.ErrNeedsReview, m.Subject)
	}

	var err error
	if pay.Amount, err = domain.ParseRupiah(amount); err != nil {
		return domain.Parsed{}, fmt.Errorf("%w: amount: %v", domain.ErrNeedsReview, err)
	}
	if when != "" {
		if pay.OccurredAt, err = parseWIB("2 January 2006 15:04", when); err != nil {
			return domain.Parsed{}, fmt.Errorf("%w: %v", domain.ErrNeedsReview, err)
		}
	}
	return domain.Parsed{Payment: pay}, nil
}
