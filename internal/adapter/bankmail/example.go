package bankmail

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/nimanizky/morgan/internal/core/domain"
)

// ExampleBank is a reference parser for a made-up sender
// (notifikasi@example-bank.test). Copy it when writing a real one: match on
// sender, pick the email type from the subject, pull each field with its own
// regex, and refuse (ErrNeedsReview) when a required field is missing.
type ExampleBank struct{}

func (ExampleBank) Name() string { return "example-bank" }

func (ExampleBank) Match(m domain.Message) bool {
	return senderDomainIs(m.From, "example-bank.test")
}

var (
	exMerchant = regexp.MustCompile(`(?im)^\s*Merchant\s*:\s*(.+)$`)
	exAmount   = regexp.MustCompile(`(?im)^\s*(?:Nominal|Jumlah)\s*:\s*(.+)$`)
	exDate     = regexp.MustCompile(`(?im)^\s*Tanggal\s*:\s*(\d{2}/\d{2}/\d{4} \d{2}:\d{2})`)
	exRef      = regexp.MustCompile(`(?im)^\s*No\.? Referensi\s*:\s*(\S+)`)
	exTo       = regexp.MustCompile(`(?im)^\s*Tujuan\s*:\s*(.+)$`)
	exDue      = regexp.MustCompile(`(?im)^\s*Jatuh Tempo\s*:\s*(\d{2}/\d{2}/\d{4})`)
	exStmt     = regexp.MustCompile(`(?im)^\s*Tanggal Tagihan\s*:\s*(\d{2}/\d{2}/\d{4})`)
	exMinDue   = regexp.MustCompile(`(?im)^\s*Pembayaran Minimum\s*:\s*(.+)$`)
	exTotalDue = regexp.MustCompile(`(?im)^\s*Total Tagihan\s*:\s*(.+)$`)
)

var jakarta = mustLoc("Asia/Jakarta")

func mustLoc(name string) *time.Location {
	l, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return l
}

// ownAccountByName maps "Tujuan" (destination) text to your own accounts so a
// top up / bill payment becomes a transfer instead of an expense.
var ownAccountByName = map[string]string{
	"gopay":        "gopay",
	"jago":         "jago",
	"bank jago":    "jago",
	"jenius kartu": "jenius-cc",
	"kartu kredit": "jenius-cc",
}

func (ExampleBank) Parse(m domain.Message) (domain.Parsed, error) {
	body := m.Body()
	subj := strings.ToLower(m.Subject)

	switch {
	case strings.Contains(subj, "promo"), strings.Contains(subj, "otp"):
		return domain.Parsed{}, domain.ErrIgnore

	case strings.Contains(subj, "tagihan kartu kredit"):
		total, err := domain.ParseRupiah(field(exTotalDue, body))
		if err != nil {
			return domain.Parsed{}, fmt.Errorf("%w: total tagihan: %v", domain.ErrNeedsReview, err)
		}
		minDue, _ := domain.ParseRupiah(field(exMinDue, body))
		stmt, err1 := time.ParseInLocation("02/01/2006", field(exStmt, body), jakarta)
		due, err2 := time.ParseInLocation("02/01/2006", field(exDue, body), jakarta)
		if err1 != nil || err2 != nil {
			return domain.Parsed{}, fmt.Errorf("%w: statement/due date", domain.ErrNeedsReview)
		}
		return domain.Parsed{CardStatement: &domain.CardStatement{
			Account: "jenius-cc", PeriodEnd: stmt, DueDate: due, AmountDue: total, MinimumDue: minDue,
		}}, nil

	case strings.Contains(subj, "transaksi kartu kredit"), strings.Contains(subj, "transfer"):
		amount, err := domain.ParseRupiah(field(exAmount, body))
		if err != nil {
			return domain.Parsed{}, fmt.Errorf("%w: amount: %v", domain.ErrNeedsReview, err)
		}
		at, err := time.ParseInLocation("02/01/2006 15:04", field(exDate, body), jakarta)
		if err != nil {
			at = m.ReceivedAt
		}
		pay := &domain.Payment{
			Direction:  domain.Out,
			Amount:     amount,
			OccurredAt: at,
			Ref:        field(exRef, body),
		}
		if strings.Contains(subj, "kartu kredit") {
			pay.Account = "jenius-cc"
			pay.Merchant = field(exMerchant, body)
			if pay.Merchant == "" {
				return domain.Parsed{}, fmt.Errorf("%w: merchant missing", domain.ErrNeedsReview)
			}
		} else {
			pay.Account = "jago"
			to := field(exTo, body)
			pay.Description = "Transfer ke " + to
			pay.Counterparty = ownAccountByName[strings.ToLower(to)]
		}
		return domain.Parsed{Payment: pay}, nil
	}
	return domain.Parsed{}, domain.ErrIgnore
}
