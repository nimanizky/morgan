package mailsource

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

const mailFmt = "Authentication-Results: mx.google.com;\r\n       dkim=pass header.i=@jago.com;\r\n       dmarc=%s (p=REJECT) header.from=jago.com\r\n" +
	"From: Jago <noreply@jago.com>\r\nSubject: s\r\nMessage-ID: <%s@jago.com>\r\nDate: %s\r\n\r\nbody\r\n"

func TestGmailFetch(t *testing.T) {
	mails := map[string]string{
		"new": fmt.Sprintf(mailFmt, "pass", "new", "Fri, 11 Dec 2026 10:00:00 +0700"),
		"old": fmt.Sprintf(mailFmt, "fail", "old", "Thu, 10 Dec 2026 10:00:00 +0700"),
	}
	gets := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/messages" {
			if r.URL.Query().Get("pageToken") == "" {
				fmt.Fprint(w, `{"messages":[{"id":"new"}],"nextPageToken":"2"}`)
				return
			}
			fmt.Fprint(w, `{"messages":[{"id":"old"}]}`)
			return
		}
		gets++
		fmt.Fprintf(w, `{"raw":%q}`, base64.URLEncoding.EncodeToString([]byte(mails[r.URL.Path[len("/messages/"):]])))
	}))
	defer srv.Close()

	g := newGmail(srv.Client(), srv.URL, "")
	msgs, err := g.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0].ExternalID != "old@jago.com" || !msgs[0].Unverified || msgs[1].Unverified {
		t.Fatalf("messages = %+v", msgs)
	}
	if msgs[0].Source != "email" || msgs[1].Source != "email" {
		t.Errorf("source = %q, %q", msgs[0].Source, msgs[1].Source)
	}
	_ = g.MarkProcessed(context.Background(), msgs[1])
	if msgs, err = g.Fetch(context.Background()); err != nil || len(msgs) != 1 || gets != 3 {
		t.Errorf("second fetch = %d messages, %d downloads, %v", len(msgs), gets, err)
	}
}

func TestDMARCIgnoresSenderSuppliedHeader(t *testing.T) {
	raw := "Authentication-Results: mx.google.com; dmarc=fail header.from=jago.com\r\n" +
		"Authentication-Results: mx.google.com; dmarc=pass header.from=jago.com\r\n\r\n"
	if dmarcPass([]byte(raw), "noreply@jago.com") {
		t.Error("lower header must not be trusted")
	}
}
