package rpc_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"connectrpc.com/connect"

	morganv1 "github.com/nimanizky/morgan/gen/morgan/v1"
	"github.com/nimanizky/morgan/gen/morgan/v1/morganv1connect"
	"github.com/nimanizky/morgan/internal/adapter/handler/rpc"
	"github.com/nimanizky/morgan/internal/app"
)

// Needs MORGAN_TEST_DATABASE_URL pointing at a disposable database.
func TestPreviewConfirmOverGRPC(t *testing.T) {
	url := os.Getenv("MORGAN_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("MORGAN_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	if err := app.Migrate(ctx, url); err != nil {
		t.Fatal(err)
	}
	a, err := app.New(ctx, app.Options{DatabaseURL: url, Location: time.UTC, StaleAfter: time.Hour,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	mux := http.NewServeMux()
	rpc.Register(mux, a.RPC(), func(h http.Handler) http.Handler { return h })
	srv := httptest.NewUnstartedServer(mux)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	c := morganv1connect.NewMorganServiceClient(srv.Client(), srv.URL, connect.WithGRPC())

	prev, err := c.PreviewTransaction(ctx, connect.NewRequest(&morganv1.PreviewTransactionRequest{
		Kind: "expense", Account: "cash", Amount: 12345, Merchant: "RPC test"}))
	if err != nil {
		t.Fatal(err)
	}
	done, err := c.ConfirmTransaction(ctx, connect.NewRequest(&morganv1.ConfirmTransactionRequest{Token: prev.Msg.Token}))
	if err != nil || !done.Msg.Created {
		t.Fatalf("confirm = %v, %v", done, err)
	}
	list, err := c.ListTransactions(ctx, connect.NewRequest(&morganv1.ListTransactionsRequest{Search: "RPC test", Limit: 1}))
	if err != nil || len(list.Msg.Transactions) != 1 || list.Msg.Transactions[0].Source != "rpc" {
		t.Fatalf("list = %v, %v", list, err)
	}
	_, err = c.ConfirmTransaction(ctx, connect.NewRequest(&morganv1.ConfirmTransactionRequest{Token: prev.Msg.Token}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("reused token: %v", err)
	}
}
