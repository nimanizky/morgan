package usecase

import (
	"context"
	"time"

	"github.com/nimanizky/morgan/internal/core/domain"
	"github.com/nimanizky/morgan/internal/core/port"
)

// CreditCards reports and configures credit cards.
type CreditCards struct {
	cards    port.CreditCardRepository
	accounts port.AccountRepository
	loc      *time.Location
}

func NewCreditCards(c port.CreditCardRepository, a port.AccountRepository, loc *time.Location) *CreditCards {
	return &CreditCards{cards: c, accounts: a, loc: loc}
}

func (u *CreditCards) SetProfile(ctx context.Context, account string, statementDay, dueOffsetDays int, limit *int64) error {
	return u.cards.SetProfile(ctx, account, statementDay, dueOffsetDays, limit)
}

// Statuses returns the status of every card with a profile.
func (u *CreditCards) Statuses(ctx context.Context, now time.Time) ([]domain.CreditCardStatus, error) {
	cards, err := u.cards.Cards(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]domain.CreditCardStatus, 0, len(cards))
	for _, c := range cards {
		st := domain.CreditCardStatus{Account: c.Account, CreditLimit: c.CreditLimit}
		st.Current = domain.CycleFor(now, c.StatementDay, c.DueOffsetDays, u.loc)
		st.LastStatement = domain.PreviousCycle(st.Current, c.StatementDay, c.DueOffsetDays, u.loc)

		bal, err := u.accounts.BalanceAt(ctx, c.Account.ID, nil)
		if err != nil {
			return nil, err
		}
		st.Outstanding = -bal

		if st.CurrentSpend, err = u.cards.NetCharges(ctx, c.Account.ID, st.Current.Start, st.Current.End.AddDate(0, 0, 1)); err != nil {
			return nil, err
		}

		// Amount due: from the bank's statement when we have it, else computed
		// as what you owed at the end of the statement date.
		afterStmt := st.LastStatement.End.AddDate(0, 0, 1)
		due, minDue, ok, err := u.cards.AmountDue(ctx, c.Account.ID, st.LastStatement.End)
		if err != nil {
			return nil, err
		}
		if ok {
			st.AmountDue, st.AmountDueSource, st.MinimumDue = due, "statement", minDue
		} else {
			endOfStmt := afterStmt.Add(-time.Nanosecond)
			b, err := u.accounts.BalanceAt(ctx, c.Account.ID, &endOfStmt)
			if err != nil {
				return nil, err
			}
			st.AmountDue, st.AmountDueSource = max(-b, 0), "computed"
		}

		if st.PaidSinceStatement, err = u.cards.PaymentsSince(ctx, c.Account.ID, afterStmt); err != nil {
			return nil, err
		}
		st.RemainingDue = max(st.AmountDue-st.PaidSinceStatement, 0)
		st.DaysUntilDue = int(st.LastStatement.DueDate.Sub(dateOf(now, u.loc)).Hours() / 24)
		out = append(out, st)
	}
	return out, nil
}

func dateOf(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}
