package mailsource

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/nimanizky/morgan/internal/core/domain"
)

// GmailScope is read-only on purpose: Morgan never changes or sends mail.
// Which messages were handled is tracked in the database, not in Gmail.
const GmailScope = "https://www.googleapis.com/auth/gmail.readonly"

// DefaultGmailQuery limits fetching to senders we parse, so OTPs and unrelated
// mail are never downloaded.
const DefaultGmailQuery = "from:(jago.com OR bca.co.id OR smbci.com) newer_than:7d"

const gmailAPI = "https://gmail.googleapis.com/gmail/v1/users/me"

// Gmail reads the finance inbox through the Gmail API.
type Gmail struct {
	client *http.Client
	query  string
	base   string

	mu      sync.Mutex
	pending map[string]string // Message-ID -> Gmail id, fetched but not yet processed
	done    map[string]bool   // Gmail ids already processed by this process
}

// OAuthConfig reads the "Desktop app" client JSON downloaded from Google Cloud.
func OAuthConfig(credentialsFile string) (*oauth2.Config, error) {
	raw, err := os.ReadFile(credentialsFile)
	if err != nil {
		return nil, fmt.Errorf("read OAuth client file: %w", err)
	}
	return google.ConfigFromJSON(raw, GmailScope)
}

// NewGmail builds a fetcher from the client file and the token saved by
// `morgan gmail-login`.
func NewGmail(ctx context.Context, credentialsFile, tokenFile, query string) (*Gmail, error) {
	cfg, err := OAuthConfig(credentialsFile)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		return nil, fmt.Errorf("read token (run `make gmail-login` first): %w", err)
	}
	var tok oauth2.Token
	if err := json.Unmarshal(raw, &tok); err != nil {
		return nil, fmt.Errorf("parse token: %w", err)
	}
	return newGmail(cfg.Client(ctx, &tok), gmailAPI, query), nil
}

func newGmail(client *http.Client, base, query string) *Gmail {
	if query == "" {
		query = DefaultGmailQuery
	}
	return &Gmail{client: client, base: base, query: query, pending: map[string]string{}, done: map[string]bool{}}
}

func (g *Gmail) get(ctx context.Context, path string, params url.Values, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.base+path+"?"+params.Encode(), nil)
	if err != nil {
		return err
	}
	res, err := g.client.Do(req)
	if err != nil {
		return fmt.Errorf("gmail: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		return fmt.Errorf("gmail %s: %s: %s", path, res.Status, body)
	}
	return json.NewDecoder(res.Body).Decode(into)
}

// Fetch returns matching messages not yet processed, oldest first.
func (g *Gmail) Fetch(ctx context.Context) ([]domain.Message, error) {
	var ids []string
	params := url.Values{"q": {g.query}, "maxResults": {"500"}}
	for {
		var page struct {
			Messages []struct {
				ID string `json:"id"`
			} `json:"messages"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := g.get(ctx, "/messages", params, &page); err != nil {
			return nil, err
		}
		for _, m := range page.Messages {
			ids = append(ids, m.ID)
		}
		if page.NextPageToken == "" {
			break
		}
		params.Set("pageToken", page.NextPageToken)
	}

	var out []domain.Message
	for _, id := range ids {
		g.mu.Lock()
		done := g.done[id]
		g.mu.Unlock()
		if done {
			continue
		}
		var res struct {
			Raw string `json:"raw"`
		}
		if err := g.get(ctx, "/messages/"+url.PathEscape(id), url.Values{"format": {"raw"}}, &res); err != nil {
			return nil, err
		}
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(res.Raw, "="))
		if err != nil {
			return nil, fmt.Errorf("gmail message %s: %w", id, err)
		}
		m, err := ParseEML(raw)
		if err != nil {
			return nil, fmt.Errorf("gmail message %s: %w", id, err)
		}
		m.Source = "email" // same as .eml files, so one mail is stored once
		if m.ExternalID == "" {
			m.ExternalID = "gmail:" + id
		}
		m.Unverified = !dmarcPass(raw, m.From)
		g.mu.Lock()
		g.pending[m.ExternalID] = id
		g.mu.Unlock()
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ReceivedAt.Before(out[j].ReceivedAt) })
	return out, nil
}

// MarkProcessed remembers the message so the next poll skips downloading it.
func (g *Gmail) MarkProcessed(_ context.Context, m domain.Message) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if id, ok := g.pending[m.ExternalID]; ok {
		g.done[id] = true
		delete(g.pending, m.ExternalID)
	}
	return nil
}

// dmarcPass reports whether Gmail itself verified that the mail really comes
// from the From domain. Anyone can write to the inbox with a bank's address in
// From. Only the topmost Authentication-Results header is trusted: Gmail adds
// it, while any lower one may have been supplied by the sender.
func dmarcPass(raw []byte, from string) bool {
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		return false
	}
	results := msg.Header["Authentication-Results"]
	_, domain, ok := strings.Cut(from, "@")
	if !ok || len(results) == 0 {
		return false
	}
	fields := strings.Split(results[0], ";")
	if strings.TrimSpace(fields[0]) != "mx.google.com" {
		return false
	}
	for _, f := range fields[1:] {
		words := strings.Fields(f)
		if len(words) == 0 || words[0] != "dmarc=pass" {
			continue
		}
		for _, w := range words[1:] {
			if strings.EqualFold(w, "header.from="+domain) {
				return true
			}
		}
	}
	return false
}
