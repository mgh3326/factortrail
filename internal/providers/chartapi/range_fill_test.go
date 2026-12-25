package chartapi

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

// Range also returns what the fill came to: a *FillError when the fill failed
// and a bucket in the range is incomplete, else nil. Its bars and read error
// are the same whatever the fill state is.
func TestRangeReportsAFailedFillWithAnIncompleteBucket(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	minute := func(i int) time.Time { return start.Add(time.Duration(i) * time.Minute) }
	// Four quarters of 15 minutes: 0 and 2 traded, 1 is the case under test,
	// 3 had no trade.
	quarters := func(second Status) map[time.Time]BarStatus {
		m := map[time.Time]BarStatus{}
		for q, s := range []Status{StatusConfirmed, second, StatusConfirmed, StatusNoTrade} {
			for i := range 15 {
				at := minute(q*15 + i)
				if s == StatusConfirmed {
					m[at] = confirmed(at, "1", "2", "0.5", "1.5", "1")
				} else {
					m[at] = status(at, s)
				}
			}
		}
		return m
	}
	cases := []struct {
		name     string
		second   Status
		fill     FillState
		wantFill bool
	}{
		{"failed fill with an incomplete bucket", StatusNotCollected, FillTimeout, true},
		{"failed fill with no incomplete bucket", StatusNoTrade, FillTimeout, false},
		{"successful fill with an incomplete bucket", StatusNotCollected, FillOK, false},
		{"partial fill with an incomplete bucket", StatusNotCollected, FillPartial, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, fill, err := Range(ctx, &fakeSource{statuses: quarters(c.second), fill: c.fill}, minuteSeries, 15*time.Minute, start, minute(60))
			if err != nil {
				t.Fatalf("read error %v", err)
			}
			var fillErr *FillError
			if c.wantFill {
				if !errors.As(fill, &fillErr) || fillErr.State != c.fill {
					t.Fatalf("fill = %v, want a FillError with %s", fill, c.fill)
				}
			} else if fill != nil {
				t.Fatalf("fill = %v, want nil", fill)
			}
			if len(got) != 2 || !got[0].OpenAt.Equal(minute(0)) || !got[1].OpenAt.Equal(minute(30)) {
				t.Fatalf("bars = %+v, want the quarters 0 and 2", got)
			}
			// The same statuses with a successful fill give the same bars.
			want, okFill, err := Range(ctx, &fakeSource{statuses: quarters(c.second), fill: FillOK}, minuteSeries, 15*time.Minute, start, minute(60))
			if err != nil || okFill != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("bars %+v, want %+v (fill %v, err %v)", got, want, okFill, err)
			}
		})
	}
}

// A direct series asks the same question of its own bars.
func TestRangeFillErrorForADirectSeries(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		bar  BarStatus
		fill FillState
		want bool
	}{
		{"failed fill with an incomplete hour", status(start, StatusIncomplete), FillTimeout, true},
		{"successful fill with an incomplete hour", status(start, StatusIncomplete), FillOK, false},
		{"failed fill with a confirmed hour", confirmed(start, "1", "2", "0.5", "1.5", "1"), FillTimeout, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := &fakeSource{statuses: map[time.Time]BarStatus{start: c.bar}, fill: c.fill}
			got, fill, err := Range(context.Background(), src, binanceBTC, time.Hour, start, start.Add(time.Hour))
			var fillErr *FillError
			if err != nil || errors.As(fill, &fillErr) != c.want || (fill != nil && !c.want) {
				t.Fatalf("bars %+v, fill %v, err %v; want a fill error %v", got, fill, err, c.want)
			}
		})
	}
}
