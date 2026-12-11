package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nimanizky/morgan/internal/db"
	"github.com/nimanizky/morgan/internal/ingest"
	"github.com/nimanizky/morgan/internal/ingest/parsers"
	"github.com/nimanizky/morgan/internal/ingest/source"
	"github.com/nimanizky/morgan/internal/ledger"
)

// Runs the whole path (migrate, ingest .eml, MCP tools) against a real
// Postgres. Needs MORGAN_TEST_DATABASE_URL pointing at an EMPTY, disposable
// database: it inserts data.
func TestEndToEnd(t *testing.T) {
	url := os.Getenv("MORGAN_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("MORGAN_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	if err := db.Migrate(ctx, url); err != nil {
		t.Fatal(err)
	}
	pool, err := db.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	loc, _ := time.LoadLocation("Asia/Jakarta")
	store := ledger.NewStore(pool, loc)

	pipe := ingest.NewPipeline(pool, store, parsers.All("TEST USER"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	for _, name := range []string{"cc-purchase.eml", "topup-gopay.eml", "cc-bill.eml", "cc-purchase.eml"} {
		raw, err := os.ReadFile("../../testdata/emails/example/" + name)
		if err != nil {
			t.Fatal(err)
		}
		m, err := source.ParseEML(raw)
		if err != nil {
			t.Fatal(err)
		}
		m.Source = "test"
		status, err := pipe.Process(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
		t.Log(name, status)
	}

	// A charge followed by its cancellation leaves no transaction behind.
	for _, name := range []string{"cc-transaction.eml", "cancelled.eml"} {
		raw, err := os.ReadFile("../../testdata/emails/jenius/" + name)
		if err != nil {
			t.Fatal(err)
		}
		m, err := source.ParseEML(raw)
		if err != nil {
			t.Fatal(err)
		}
		m.Source = "test"
		if status, err := pipe.Process(ctx, m); err != nil || status != "parsed" {
			t.Fatalf("%s: %s, %v", name, status, err)
		}
	}

	st, ct := mcp.NewInMemoryTransports()
	server := New(store, Options{Location: loc, StaleAfter: 14 * 24 * time.Hour})
	if _, err := server.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		b, _ := json.Marshal(res.StructuredContent)
		if res.IsError {
			c, _ := json.Marshal(res.Content)
			t.Fatalf("%s: %s", name, c)
		}
		t.Log(name, string(b))
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return out
	}

	call("set_credit_card", map[string]any{"account": "jenius-cc", "statement_day": 25, "due_offset_days": 20})
	prev := call("preview_transaction", map[string]any{"kind": "expense", "account": "cash", "amount": 25000, "category": "food", "merchant": "Warteg", "idempotency_key": "k1"})
	call("confirm_transaction", map[string]any{"token": prev["token"]})
	call("record_balance_check", map[string]any{"account": "cash", "balance": -25000})
	call("list_accounts", nil)
	call("get_balances", nil)
	call("get_credit_card_status", nil)
	if got := len(call("list_transactions", nil)["transactions"].([]any)); got != 3 {
		t.Errorf("transactions = %d, want 3", got)
	}
}
