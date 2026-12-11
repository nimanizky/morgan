package usecase

import (
	"context"
	"time"

	"github.com/nimanizky/morgan/internal/core/domain"
	"github.com/nimanizky/morgan/internal/core/port"
)

// Accounts lists accounts, their balances and records balance checks.
type Accounts struct {
	repo       port.AccountRepository
	loc        *time.Location
	staleAfter time.Duration
}

func NewAccounts(r port.AccountRepository, loc *time.Location, staleAfter time.Duration) *Accounts {
	return &Accounts{repo: r, loc: loc, staleAfter: staleAfter}
}

func (u *Accounts) List(ctx context.Context) ([]domain.Account, error) {
	return u.repo.List(ctx)
}

// Balances returns computed vs real balance for every asset, liability and
// investment account.
func (u *Accounts) Balances(ctx context.Context, now time.Time) ([]domain.Balance, error) {
	accts, err := u.repo.List(ctx, domain.Asset, domain.Liability, domain.Investment)
	if err != nil {
		return nil, err
	}
	out := make([]domain.Balance, 0, len(accts))
	for _, a := range accts {
		b := domain.Balance{Account: a}
		if b.Computed, err = u.repo.BalanceAt(ctx, a.ID, nil); err != nil {
			return nil, err
		}
		check, err := u.repo.LastBalanceCheck(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		if check != nil {
			computedThen, err := u.repo.BalanceAt(ctx, a.ID, &check.AsOf)
			if err != nil {
				return nil, err
			}
			diff := check.Balance - computedThen
			b.LastCheckAt, b.LastCheckBalance, b.LastCheckSource = &check.AsOf, &check.Balance, check.Source
			b.ComputedAtCheck, b.Diff = &computedThen, &diff
		}
		b.Status = domain.BalanceStatusFor(b.Diff, b.LastCheckAt, now, u.staleAfter)
		out = append(out, b)
	}
	return out, nil
}

// RecordCheck stores a real balance. asOf is local "YYYY-MM-DD[ HH:MM]", empty
// for now; a bare date means the end of that day. source defaults to manual.
func (u *Accounts) RecordCheck(ctx context.Context, account string, balance int64, asOf, source string) (int64, error) {
	at := time.Now()
	if asOf != "" {
		var err error
		if at, err = domain.ParseLocalTime(asOf, u.loc); err != nil {
			return 0, err
		}
		if len(asOf) == len("2006-01-02") {
			at = at.AddDate(0, 0, 1).Add(-time.Second)
		}
	}
	if source == "" {
		source = "manual"
	}
	return u.repo.AddBalanceCheck(ctx, account, port.BalanceCheck{AsOf: at, Balance: balance, Source: source})
}
