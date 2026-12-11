// Package bankmail holds one deterministic parser per email sender.
//
// Adding a parser for a new sender:
//  1. Download 3-5 real emails of each type (purchase, transfer, top up,
//     bill) as .eml into testdata/emails/<sender>/ (redact names/acct no.).
//  2. Write a parser with regexes for the fields, plus a table test over those
//     files.
//  3. Register it in All().
//
// Anything a parser is not sure about returns domain.ErrNeedsReview, so it
// shows up in the review queue instead of becoming a wrong transaction.
package bankmail

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/nimanizky/morgan/internal/core/domain"
	"github.com/nimanizky/morgan/internal/core/port"
)

// All returns the parsers in match order. owner is your name as banks print
// it; it is how a transfer to your own account is told apart from a payment.
func All(owner string) []port.Parser {
	return []port.Parser{
		ExampleBank{},
		// Placeholders until we have real sample emails. Sender domains are
		// best guesses: verify against the finance inbox.
		Jago{Owner: owner},
		BCA{},
		pending{name: "gopay", domains: []string{"gojek.com", "gopay.co.id"}},
		Jenius{},
		pending{name: "shopee", domains: []string{"shopee.co.id"}},
	}
}

func senderDomainIs(from string, domains ...string) bool {
	at := strings.LastIndex(from, "@")
	if at < 0 {
		return false
	}
	d := strings.ToLower(from[at+1:])
	for _, want := range domains {
		if d == want || strings.HasSuffix(d, "."+want) {
			return true
		}
	}
	return false
}

// pending recognises a sender we haven't written a template for yet.
type pending struct {
	name    string
	domains []string
}

func (p pending) Name() string                { return p.name }
func (p pending) Match(m domain.Message) bool { return senderDomainIs(m.From, p.domains...) }
func (p pending) Parse(domain.Message) (domain.Parsed, error) {
	return domain.Parsed{}, fmt.Errorf("%w: no %s template yet, add sample emails", domain.ErrNeedsReview, p.name)
}

// field returns the first capture group of re in s, trimmed.
func field(re *regexp.Regexp, s string) string {
	m := re.FindStringSubmatch(s)
	if len(m) < 2 {
		return ""
	}
	return strings.TrimSpace(m[1])
}

// after returns the value following a label in a stripped email: either on the
// same line ("Label: value") or on the next one, skipping a lone colon.
func after(body, label string) string {
	var lines []string
	for _, l := range strings.Split(body, "\n") {
		if l = strings.TrimSpace(l); l != "" && l != ":" {
			lines = append(lines, l)
		}
	}
	for i, l := range lines {
		name, value, _ := strings.Cut(l, ":")
		if !strings.EqualFold(strings.TrimSpace(name), label) {
			continue
		}
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
		if i+1 < len(lines) {
			return lines[i+1]
		}
	}
	return ""
}

// parseWIB reads a bank timestamp that ends in "WIB".
func parseWIB(layout, s string) (time.Time, error) {
	v, ok := strings.CutSuffix(strings.TrimSpace(s), "WIB")
	if !ok {
		return time.Time{}, fmt.Errorf("time %q is not in WIB", s)
	}
	return time.ParseInLocation(layout, strings.TrimSpace(strings.ReplaceAll(v, ",", "")), jakarta)
}
