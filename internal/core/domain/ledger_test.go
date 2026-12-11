package domain

import (
	"testing"
	"time"
)

var wib = time.FixedZone("WIB", 7*3600)

func day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, wib) }

func TestCycleFor(t *testing.T) {
	cases := []struct {
		at              time.Time
		stmtDay         int
		start, end, due time.Time
	}{
		{day(2026, 12, 11), 25, day(2026, 11, 26), day(2026, 12, 25), day(2027, 1, 14)},
		{day(2026, 12, 25), 25, day(2026, 11, 26), day(2026, 12, 25), day(2027, 1, 14)},
		{day(2026, 12, 26), 25, day(2026, 12, 26), day(2027, 1, 25), day(2027, 2, 14)},
		{day(2027, 2, 10), 31, day(2027, 2, 1), day(2027, 2, 28), day(2027, 3, 20)},
	}
	for _, c := range cases {
		got := CycleFor(c.at, c.stmtDay, 20, wib)
		if !got.Start.Equal(c.start) || !got.End.Equal(c.end) || !got.DueDate.Equal(c.due) {
			t.Errorf("CycleFor(%s, %d) = %+v", c.at.Format(time.DateOnly), c.stmtDay, got)
		}
	}
}

func TestEntryBuild(t *testing.T) {
	now := day(2026, 12, 11)
	tx, err := Entry{Kind: "expense", Account: "jenius-cc", Amount: 42000, Category: "food", Merchant: "Kopi"}.Build(now, wib, "mcp")
	if err != nil {
		t.Fatal(err)
	}
	if tx.Postings[0] != (Posting{AccountCode: "jenius-cc", Amount: -42000}) ||
		tx.Postings[1] != (Posting{AccountCode: "expense:food", Amount: 42000}) {
		t.Errorf("postings = %+v", tx.Postings)
	}
	bad := []Entry{
		{Kind: "expense", Account: "bca", Amount: -1},
		{Kind: "transfer", Account: "bca", Amount: 1},
		{Kind: "transfer", Account: "bca", ToAccount: "expense:food", Amount: 1},
		{Kind: "nope", Account: "bca", Amount: 1},
	}
	for _, e := range bad {
		if _, err := e.Build(now, wib, "mcp"); err == nil {
			t.Errorf("Build(%+v) should fail", e)
		}
	}
}

func TestBalanceStatus(t *testing.T) {
	now := day(2026, 12, 11)
	recent, old := day(2026, 12, 10), day(2026, 11, 1)
	zero, off := int64(0), int64(-62000)
	for want, got := range map[BalanceStatus]BalanceStatus{
		StatusOK:        BalanceStatusFor(&zero, &recent, now, 14*24*time.Hour),
		StatusDiff:      BalanceStatusFor(&off, &recent, now, 14*24*time.Hour),
		StatusStale:     BalanceStatusFor(&zero, &old, now, 14*24*time.Hour),
		StatusUnchecked: BalanceStatusFor(nil, nil, now, 14*24*time.Hour),
	} {
		if got != want {
			t.Errorf("got %s want %s", got, want)
		}
	}
}
