package chartseries

import (
	"testing"
	"time"
)

func TestMissedSession(t *testing.T) {
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	utc := func(y int, m time.Month, d, hour, minute int) time.Time {
		return time.Date(y, m, d, hour, minute, 0, 0, time.UTC)
	}
	late := utc(2026, 12, 31, 0, 0)
	var none time.Time
	for _, c := range []struct {
		name                string
		market              string
		after, before, asOf time.Time
		want                bool
	}{
		{"next weekday stored", "us", day(2026, 1, 8), day(2026, 1, 9), late, false},
		{"weekend between", "us", day(2026, 1, 9), day(2026, 1, 12), late, false},
		{"holiday between", "us", day(2026, 1, 16), day(2026, 1, 20), late, false},
		{"session between", "us", day(2026, 1, 8), day(2026, 1, 12), late, true},
		{"kr lunar new year", "kr", day(2026, 2, 13), day(2026, 2, 19), late, false},
		{"newest row, session open", "us", day(2026, 1, 8), none, utc(2026, 1, 9, 20, 59), false},
		{"newest row, session closed", "us", day(2026, 1, 8), none, utc(2026, 1, 9, 21, 0), true},
		// 13:00 in New York.
		{"early close", "us", day(2026, 11, 25), none, utc(2026, 11, 27, 18, 0), true},
		// 20:00 in Seoul.
		{"kr session open", "kr", day(2026, 1, 8), none, utc(2026, 1, 9, 10, 59), false},
		{"kr session closed", "kr", day(2026, 1, 8), none, utc(2026, 1, 9, 11, 0), true},
		{"outside the calendar", "us", day(2050, 12, 30), none, late, true},
	} {
		if got := MissedSession(c.market, c.after, c.before, c.asOf); got != c.want {
			t.Errorf("%s = %v, want %v", c.name, got, c.want)
		}
	}
}
