// Package rpc serves the use cases over Connect, which also speaks gRPC and
// gRPC-Web on the same port.
package rpc

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"connectrpc.com/connect"
	"connectrpc.com/grpcreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	morganv1 "github.com/nimanizky/morgan/gen/morgan/v1"
	"github.com/nimanizky/morgan/gen/morgan/v1/morganv1connect"
	"github.com/nimanizky/morgan/internal/core/domain"
	"github.com/nimanizky/morgan/internal/core/usecase"
)

// UseCases is what the handler calls.
type UseCases struct {
	Transactions *usecase.Transactions
	Accounts     *usecase.Accounts
	CreditCards  *usecase.CreditCards
}

// Register adds the service and gRPC reflection (for grpcurl, Postman) to mux.
// wrap puts authentication around every route.
func Register(mux *http.ServeMux, uc UseCases, wrap func(http.Handler) http.Handler) {
	path, h := morganv1connect.NewMorganServiceHandler(&Handler{uc})
	mux.Handle(path, wrap(h))
	r := grpcreflect.NewStaticReflector(morganv1connect.MorganServiceName)
	for _, v := range []func(*grpcreflect.Reflector, ...connect.HandlerOption) (string, http.Handler){
		grpcreflect.NewHandlerV1, grpcreflect.NewHandlerV1Alpha,
	} {
		p, h := v(r)
		mux.Handle(p, wrap(h))
	}
}

// Handler implements morganv1connect.MorganServiceHandler.
type Handler struct{ uc UseCases }

func (h *Handler) ListAccounts(ctx context.Context, _ *connect.Request[morganv1.ListAccountsRequest]) (*connect.Response[morganv1.ListAccountsResponse], error) {
	accts, err := h.uc.Accounts.List(ctx)
	if err != nil {
		return nil, fail(err)
	}
	out := &morganv1.ListAccountsResponse{}
	for _, a := range accts {
		out.Accounts = append(out.Accounts, account(a))
	}
	return connect.NewResponse(out), nil
}

func (h *Handler) GetBalances(ctx context.Context, _ *connect.Request[morganv1.GetBalancesRequest]) (*connect.Response[morganv1.GetBalancesResponse], error) {
	bals, err := h.uc.Accounts.Balances(ctx, time.Now())
	if err != nil {
		return nil, fail(err)
	}
	out := &morganv1.GetBalancesResponse{}
	for _, b := range bals {
		v := &morganv1.Balance{
			Account: account(b.Account), Computed: b.Computed, Status: string(b.Status),
			LastCheckBalance: b.LastCheckBalance, Diff: b.Diff,
		}
		if b.LastCheckAt != nil {
			v.LastCheckAt = timestamppb.New(*b.LastCheckAt)
		}
		out.Balances = append(out.Balances, v)
	}
	return connect.NewResponse(out), nil
}

func (h *Handler) ListTransactions(ctx context.Context, req *connect.Request[morganv1.ListTransactionsRequest]) (*connect.Response[morganv1.ListTransactionsResponse], error) {
	m := req.Msg
	txs, err := h.uc.Transactions.List(ctx, usecase.ListQuery{
		Account: m.Account, From: m.From, To: m.To, Search: m.Search, Limit: int(m.Limit)})
	if err != nil {
		return nil, fail(err)
	}
	out := &morganv1.ListTransactionsResponse{}
	for _, t := range txs {
		out.Transactions = append(out.Transactions, &morganv1.Transaction{
			Id: t.ID, OccurredAt: timestamppb.New(t.OccurredAt), Description: t.Description,
			Merchant: t.Merchant, Category: t.Category, Kind: t.Kind, Source: t.Source,
			Status: t.Status, ExternalRef: t.ExternalRef, Postings: postings(t.Postings),
		})
	}
	return connect.NewResponse(out), nil
}

func (h *Handler) GetCreditCardStatus(ctx context.Context, _ *connect.Request[morganv1.GetCreditCardStatusRequest]) (*connect.Response[morganv1.GetCreditCardStatusResponse], error) {
	cards, err := h.uc.CreditCards.Statuses(ctx, time.Now())
	if err != nil {
		return nil, fail(err)
	}
	out := &morganv1.GetCreditCardStatusResponse{}
	for _, c := range cards {
		out.Cards = append(out.Cards, &morganv1.CreditCardStatus{
			Account: account(c.Account), Outstanding: c.Outstanding, CreditLimit: c.CreditLimit,
			CurrentCycleSpend: c.CurrentSpend,
			StatementDate:     timestamppb.New(c.LastStatement.End), DueDate: timestamppb.New(c.LastStatement.DueDate),
			AmountDue: c.AmountDue, AmountDueSource: c.AmountDueSource,
			PaidSinceStatement: c.PaidSinceStatement, RemainingDue: c.RemainingDue,
			DaysUntilDue: int32(c.DaysUntilDue),
		})
	}
	return connect.NewResponse(out), nil
}

func (h *Handler) PreviewTransaction(ctx context.Context, req *connect.Request[morganv1.PreviewTransactionRequest]) (*connect.Response[morganv1.PreviewTransactionResponse], error) {
	m := req.Msg
	p, err := h.uc.Transactions.Preview(ctx, domain.Entry{
		Kind: m.Kind, Account: m.Account, ToAccount: m.ToAccount, Amount: m.Amount,
		Category: m.Category, Merchant: m.Merchant, Description: m.Description, Date: m.Date,
	}, m.IdempotencyKey, "rpc")
	if err != nil {
		// Everything Preview rejects is bad input.
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	return connect.NewResponse(&morganv1.PreviewTransactionResponse{
		Token: p.Token, ExpiresAt: timestamppb.New(p.ExpiresAt), Postings: postings(p.Postings), Summary: p.Summary,
	}), nil
}

func (h *Handler) ConfirmTransaction(ctx context.Context, req *connect.Request[morganv1.ConfirmTransactionRequest]) (*connect.Response[morganv1.ConfirmTransactionResponse], error) {
	id, created, err := h.uc.Transactions.Confirm(ctx, req.Msg.Token)
	if err != nil {
		return nil, fail(err)
	}
	return connect.NewResponse(&morganv1.ConfirmTransactionResponse{TransactionId: id, Created: created}), nil
}

func (h *Handler) RecordBalanceCheck(ctx context.Context, req *connect.Request[morganv1.RecordBalanceCheckRequest]) (*connect.Response[morganv1.RecordBalanceCheckResponse], error) {
	m := req.Msg
	id, err := h.uc.Accounts.RecordCheck(ctx, m.Account, m.Balance, m.AsOf, m.Source)
	if err != nil {
		return nil, fail(err)
	}
	return connect.NewResponse(&morganv1.RecordBalanceCheckResponse{Id: id}), nil
}

func (h *Handler) SetCreditCard(ctx context.Context, req *connect.Request[morganv1.SetCreditCardRequest]) (*connect.Response[morganv1.SetCreditCardResponse], error) {
	m := req.Msg
	if err := h.uc.CreditCards.SetProfile(ctx, m.Account, int(m.StatementDay), int(m.DueOffsetDays), m.CreditLimit); err != nil {
		return nil, fail(err)
	}
	return connect.NewResponse(&morganv1.SetCreditCardResponse{}), nil
}

// fail maps domain errors to codes. Other errors are logged, not sent, so
// database details stay on the server.
func fail(err error) error {
	switch {
	case errors.Is(err, domain.ErrUnknownAccount):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, domain.ErrTokenInvalid):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}
	slog.Error("rpc", "err", err)
	return connect.NewError(connect.CodeInternal, errors.New("internal error, see server log"))
}

func account(a domain.Account) *morganv1.Account {
	return &morganv1.Account{Code: a.Code, Name: a.Name, Kind: string(a.Kind), Institution: a.Institution, Currency: a.Currency}
}

func postings(ps []domain.Posting) []*morganv1.Posting {
	out := make([]*morganv1.Posting, len(ps))
	for i, p := range ps {
		out[i] = &morganv1.Posting{Account: p.AccountCode, Amount: p.Amount, Memo: p.Memo}
	}
	return out
}
