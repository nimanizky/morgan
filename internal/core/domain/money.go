package domain

import (
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
)

var rupiahRe = regexp.MustCompile(`(?i)(?:rp\.?|idr)\s*([0-9][0-9.,]*)`)

// ParseRupiah reads Indonesian-formatted amounts: "Rp 1.250.000", "Rp1.250.000,00",
// "IDR 42,000.00", "Rp. 50.000". Decimals are dropped (rupiah has no minor
// unit in practice). It returns the first amount found in s.
func ParseRupiah(s string) (int64, error) {
	m := rupiahRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("no rupiah amount in %q", s)
	}
	return parseNumber(m[1])
}

func parseNumber(n string) (int64, error) {
	n = strings.TrimRight(n, ".,")
	// Decide which separator is the decimal one: a trailing group of exactly
	// 1-2 digits after the last separator is a decimal part.
	last := strings.LastIndexAny(n, ".,")
	if last >= 0 && len(n)-last-1 <= 2 {
		n = n[:last]
	}
	n = strings.NewReplacer(".", "", ",", "").Replace(n)
	if n == "" {
		return 0, fmt.Errorf("empty amount")
	}
	return strconv.ParseInt(n, 10, 64)
}

var (
	tagRe   = regexp.MustCompile(`(?s)<(script|style).*?</(script|style)>|<[^>]+>`)
	spaceRe = regexp.MustCompile(`[ \t\r\f\v]+`)
	nlRe    = regexp.MustCompile(`\n\s*\n+`)
)

// StripHTML turns an HTML email into rough plain text for regex parsing.
func StripHTML(s string) string {
	s = regexp.MustCompile(`(?i)<br\s*/?>|</(p|div|tr|li|h[1-6])>`).ReplaceAllString(s, "\n")
	s = tagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = spaceRe.ReplaceAllString(s, " ")
	s = nlRe.ReplaceAllString(s, "\n")
	return strings.TrimSpace(s)
}
