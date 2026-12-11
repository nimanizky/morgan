package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Entry is the simple, fixed format used by MCP clients and manual input.
// Build turns it into balanced postings, so callers never deal with signs.
type Entry struct {
	Kind        string `json:"kind" jsonschema:"expense, income, transfer, cc_payment, or opening (starting balance)"`
	Account     string `json:"account" jsonschema:"account code the money leaves (expense, transfer, cc_payment) or enters (income, opening)"`
	ToAccount   string `json:"to_account,omitempty" jsonschema:"destination account code, only for transfer and cc_payment"`
	Amount      int64  `json:"amount" jsonschema:"rupiah as a positive integer; for opening use a negative number if you owe money"`
	Category    string `json:"category,omitempty" jsonschema:"expense: food, groceries, mobility, shopping, subscription, bills, fees. income: salary, other"`
	Merchant    string `json:"merchant,omitempty"`
	Description string `json:"description,omitempty"`
	Date        string `json:"date,omitempty" jsonschema:"YYYY-MM-DD or YYYY-MM-DD HH:MM in local time; default now"`
}

// Build validates the entry and produces a transaction.
func (e Entry) Build(now time.Time, loc *time.Location, source string) (NewTransaction, error) {
	var t NewTransaction
	if e.Account == "" {
		return t, errors.New("account is required")
	}
	if e.Kind == "opening" {
		if e.Amount == 0 {
			return t, errors.New("amount cannot be zero")
		}
	} else if e.Amount <= 0 {
		return t, errors.New("amount must be a positive number of rupiah")
	}

	at := now
	if e.Date != "" {
		var err error
		if at, err = ParseLocalTime(e.Date, loc); err != nil {
			return t, err
		}
	}

	t = NewTransaction{
		OccurredAt:  at,
		Description: firstNonEmpty(e.Description, e.Merchant),
		Merchant:    e.Merchant,
		Kind:        e.Kind,
		Source:      source,
	}
	move := func(from, to string) []Posting {
		return []Posting{{AccountCode: from, Amount: -e.Amount}, {AccountCode: to, Amount: e.Amount}}
	}

	switch e.Kind {
	case "expense":
		t.Category = firstNonEmpty(e.Category, "uncategorized")
		t.Postings = move(e.Account, "expense:"+t.Category)
	case "income":
		t.Category = firstNonEmpty(e.Category, "other")
		t.Postings = move("income:"+t.Category, e.Account)
	case "transfer", "cc_payment":
		if e.ToAccount == "" || e.ToAccount == e.Account {
			return t, errors.New("to_account is required and must differ from account")
		}
		if strings.Contains(e.Account, ":") || strings.Contains(e.ToAccount, ":") {
			return t, errors.New("transfers move money between your own accounts, not categories")
		}
		t.Description = firstNonEmpty(t.Description, fmt.Sprintf("%s → %s", e.Account, e.ToAccount))
		t.Postings = move(e.Account, e.ToAccount)
	case "opening":
		t.Description = firstNonEmpty(t.Description, "Opening balance "+e.Account)
		t.Postings = move("equity:opening", e.Account)
	default:
		return t, fmt.Errorf("unknown kind %q", e.Kind)
	}
	t.Description = firstNonEmpty(t.Description, e.Kind)
	return t, t.Validate()
}

// ParseLocalTime reads "YYYY-MM-DD" or "YYYY-MM-DD HH:MM" in loc.
func ParseLocalTime(s string, loc *time.Location) (time.Time, error) {
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("bad date %q: use YYYY-MM-DD or YYYY-MM-DD HH:MM", s)
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
