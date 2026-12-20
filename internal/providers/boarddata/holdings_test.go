package boarddata

import (
	"testing"
	"time"
)

func TestScanHoldings(t *testing.T) {
	observed := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	rows := &fakeHoldingsRows{rows: []fakeHolding{
		{"kis", "abc123", observed, `[{"symbol":"005930","quantity":12345678901234567890.00200,"average_cost":"189400.00","mark":190000,"mark_asof":"2026-12-21T01:00:00Z","currency":"KRW","cash":"9"},{"symbol":"000660"},{"quantity":5}]`},
		{"toss", "def456", observed.Add(-time.Hour), `[{"symbol":"005930","quantity":"12","average_cost":184000.01}]`},
		{"kis", "ghi789", observed, `null`},
	}}
	got, err := scanHoldings(rows)
	if err != nil || len(got.Accounts) != 2 || got.Skipped != 3 {
		t.Fatalf("snapshot = %+v, err = %v", got, err)
	}
	kis, toss := got.Accounts[0], got.Accounts[1]
	if kis.Broker != "kis" || kis.Label != "kis-abc123" || !kis.ObservedAt.Equal(observed) ||
		toss.Broker != "toss" || toss.Label != "toss-def456" || !toss.ObservedAt.Equal(observed.Add(-time.Hour)) ||
		len(kis.Rows) != 1 || len(toss.Rows) != 1 {
		t.Fatalf("accounts = %+v", got.Accounts)
	}
	row := kis.Rows[0]
	if row.Symbol != "005930" || row.Quantity != "12345678901234567890.00200" ||
		row.AverageCost != "189400.00" || row.Mark != "190000" ||
		row.MarkAsOf != "2026-12-21T01:00:00Z" || row.Currency != "KRW" ||
		toss.Rows[0].Symbol != row.Symbol || toss.Rows[0].AverageCost != "184000.01" {
		t.Fatalf("rows = %+v / %+v", kis.Rows, toss.Rows)
	}
}

type fakeHolding struct {
	broker, suffix string
	observedAt     time.Time
	raw            string
}

type fakeHoldingsRows struct {
	rows []fakeHolding
}

func (f *fakeHoldingsRows) Next() bool { return len(f.rows) > 0 }
func (f *fakeHoldingsRows) Err() error { return nil }

func (f *fakeHoldingsRows) Scan(dst ...any) error {
	row := f.rows[0]
	f.rows = f.rows[1:]
	*dst[0].(*string) = row.broker
	*dst[1].(*string) = row.suffix
	*dst[2].(*time.Time) = row.observedAt
	*dst[3].(*[]byte) = []byte(row.raw)
	return nil
}
