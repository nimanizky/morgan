// Package mailsource holds message fetchers: a local .eml folder for testing
// parsers, and the Gmail API for the finance inbox.
package mailsource

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nimanizky/morgan/internal/core/domain"
)

// EmlDir reads *.eml files from a folder. In Gmail: open an email, ⋮ →
// "Download message" gives you an .eml. Drop it here to test a parser.
// Processed files move to <dir>/processed.
type EmlDir struct {
	Dir string
}

func (e EmlDir) Fetch(ctx context.Context) ([]domain.Message, error) {
	paths, err := filepath.Glob(filepath.Join(e.Dir, "*.eml"))
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	var out []domain.Message
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		m, err := ParseEML(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(p), err)
		}
		m.Source = "email"
		if m.ExternalID == "" {
			m.ExternalID = filepath.Base(p)
		}
		out = append(out, m)
	}
	// Oldest first, so a cancellation is seen after the charge it cancels.
	sort.SliceStable(out, func(i, j int) bool { return out[i].ReceivedAt.Before(out[j].ReceivedAt) })
	return out, nil
}

func (e EmlDir) MarkProcessed(ctx context.Context, m domain.Message) error {
	// Files are matched by Message-ID, so we look them up again.
	paths, _ := filepath.Glob(filepath.Join(e.Dir, "*.eml"))
	done := filepath.Join(e.Dir, "processed")
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		pm, err := ParseEML(raw)
		if err != nil {
			continue
		}
		if pm.ExternalID == m.ExternalID || filepath.Base(p) == m.ExternalID {
			if err := os.MkdirAll(done, 0o755); err != nil {
				return err
			}
			return os.Rename(p, filepath.Join(done, filepath.Base(p)))
		}
	}
	return nil
}

// ParseEML decodes an RFC 5322 message into an domain.Message.
func ParseEML(raw []byte) (domain.Message, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return domain.Message{}, err
	}
	dec := new(mime.WordDecoder)
	subject, err := dec.DecodeHeader(msg.Header.Get("Subject"))
	if err != nil {
		subject = msg.Header.Get("Subject")
	}
	from := msg.Header.Get("From")
	if addr, err := mail.ParseAddress(from); err == nil {
		from = addr.Address
	}
	received, err := msg.Header.Date()
	if err != nil {
		received = time.Now()
	}
	m := domain.Message{
		ExternalID: strings.Trim(msg.Header.Get("Message-Id"), "<> "),
		From:       strings.ToLower(from),
		Subject:    subject,
		ReceivedAt: received,
	}
	if err := walkPart(msg.Header.Get("Content-Type"), msg.Header.Get("Content-Transfer-Encoding"), msg.Body, &m); err != nil {
		return m, err
	}
	return m, nil
}

func walkPart(contentType, encoding string, body io.Reader, m *domain.Message) error {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = "text/plain"
	}
	if strings.HasPrefix(mediaType, "multipart/") {
		mr := multipart.NewReader(body, params["boundary"])
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			if err := walkPart(part.Header.Get("Content-Type"), part.Header.Get("Content-Transfer-Encoding"), part, m); err != nil {
				return err
			}
		}
	}
	var r io.Reader = body
	switch strings.ToLower(encoding) {
	case "quoted-printable":
		r = quotedprintable.NewReader(body)
	case "base64":
		r = base64.NewDecoder(base64.StdEncoding, body)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	switch mediaType {
	case "text/plain":
		if m.Text == "" {
			m.Text = string(b)
		}
	case "text/html":
		if m.HTML == "" {
			m.HTML = string(b)
		}
	}
	return nil
}
