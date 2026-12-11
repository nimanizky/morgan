package domain

import (
	"errors"
	"strings"
	"time"
)

// Message is one inbound email, already decoded to text/HTML.
type Message struct {
	Source     string // "email" for both Gmail and .eml files, so one mail is stored once
	ExternalID string // Gmail id or Message-ID header
	From       string // sender address, lowercased
	Subject    string
	ReceivedAt time.Time
	Text       string
	HTML       string
	// Unverified is set when the source cannot confirm the sender; such mail
	// is never turned into transactions without review.
	Unverified bool
}

// Body returns the plain-text body, falling back to stripped HTML.
func (m Message) Body() string {
	// Some senders (BCA) ship a placeholder "-" as the plain-text part.
	if len(strings.TrimSpace(m.Text)) > 20 || m.HTML == "" {
		return m.Text
	}
	return StripHTML(m.HTML)
}

type Direction string

const (
	Out Direction = "out" // money left the account (purchase, transfer out, top up)
	In  Direction = "in"  // money came in (salary, refund, transfer in)
)

// Payment is money that moved through one of your accounts.
type Payment struct {
	Account      string // account code the email is about: "jago", "jenius-cc", "gopay"
	Direction    Direction
	Amount       int64  // always positive, in rupiah
	Counterparty string // account code when the other side is also yours ("gopay" for a top up); empty otherwise
	Merchant     string
	Description  string
	OccurredAt   time.Time
	Ref          string // bank reference number, if the email shows one
}

// Order is a merchant's order-detail email (Shopee etc.). It never creates
// postings; it gets matched to the bank/CC charge for the same purchase.
type Order struct {
	Merchant    string // "shopee"
	OrderRef    string
	OrderedAt   time.Time
	Total       int64
	PaymentHint string // what the email says was used to pay
	Items       []OrderItem
}

type OrderItem struct {
	Name     string `json:"name"`
	Quantity int    `json:"quantity"`
	Price    int64  `json:"price"`
}

// CardStatement is a credit card bill notification (statement date, due date,
// amount due). It fills credit_card_statements.
type CardStatement struct {
	Account    string
	PeriodEnd  time.Time
	DueDate    time.Time
	AmountDue  int64
	MinimumDue int64
}

// Reversal cancels an earlier charge (a cancelled or voided card transaction).
type Reversal struct {
	Account    string
	Amount     int64     // positive
	OccurredAt time.Time // the time the email shows, normally the original charge's
}

// Parsed is what a parser extracted. Exactly one field is set, or none when
// the email is not financial (promo, OTP...).
type Parsed struct {
	Payment       *Payment
	Order         *Order
	CardStatement *CardStatement
	Reversal      *Reversal
}

var (
	// ErrIgnore means the email is from a known sender but is not a
	// transaction (promo, OTP, login alert).
	ErrIgnore = errors.New("not a transaction email")
	// ErrNeedsReview means the parser recognised the sender but could not
	// extract the fields with confidence.
	ErrNeedsReview = errors.New("needs review")
)
