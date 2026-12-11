package domain

import "time"

// Cycle is one credit card billing period, in the card's local time zone.
// Start and End are dates (midnight); End is the statement date and is
// inclusive.
type Cycle struct {
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	DueDate time.Time `json:"due_date"`
}

// statementDate returns the statement date for the given year/month, clamping
// statementDay to the month length (statement day 31 in February = Feb 28/29).
func statementDate(year int, month time.Month, statementDay int, loc *time.Location) time.Time {
	last := time.Date(year, month+1, 0, 0, 0, 0, 0, loc).Day()
	d := statementDay
	if d > last {
		d = last
	}
	return time.Date(year, month, d, 0, 0, 0, 0, loc)
}

// CycleFor returns the billing cycle that contains t.
func CycleFor(t time.Time, statementDay, dueOffsetDays int, loc *time.Location) Cycle {
	t = t.In(loc)
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	end := statementDate(day.Year(), day.Month(), statementDay, loc)
	if day.After(end) {
		y, m := day.Year(), day.Month()+1
		if m > 12 {
			y, m = y+1, 1
		}
		end = statementDate(y, m, statementDay, loc)
	}
	py, pm := end.Year(), end.Month()-1
	if pm < 1 {
		py, pm = py-1, 12
	}
	prevEnd := statementDate(py, pm, statementDay, loc)
	return Cycle{
		Start:   prevEnd.AddDate(0, 0, 1),
		End:     end,
		DueDate: end.AddDate(0, 0, dueOffsetDays),
	}
}

// PreviousCycle returns the cycle right before c.
func PreviousCycle(c Cycle, statementDay, dueOffsetDays int, loc *time.Location) Cycle {
	return CycleFor(c.Start.AddDate(0, 0, -1), statementDay, dueOffsetDays, loc)
}

// CreditCardStatus is what you need to know about a card today.
type CreditCardStatus struct {
	Account      Account `json:"account"`
	Outstanding  int64   `json:"outstanding"` // everything you owe right now (positive = owed)
	CreditLimit  *int64  `json:"credit_limit,omitempty"`
	Current      Cycle   `json:"current_cycle"`
	CurrentSpend int64   `json:"current_cycle_spend"` // net charges so far this cycle

	LastStatement      Cycle  `json:"last_statement"`
	AmountDue          int64  `json:"amount_due"`        // what the last statement asks you to pay
	AmountDueSource    string `json:"amount_due_source"` // "statement" (from the bank) or "computed"
	MinimumDue         *int64 `json:"minimum_due,omitempty"`
	PaidSinceStatement int64  `json:"paid_since_statement"`
	RemainingDue       int64  `json:"remaining_due"`
	DaysUntilDue       int    `json:"days_until_due"`
}
