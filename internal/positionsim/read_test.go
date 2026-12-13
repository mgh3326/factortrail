package positionsim

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type fakeMinutes struct {
	bars  map[time.Time]chartapi.BarStatus
	err   error
	calls []chartapi.Query
}

func (f *fakeMinutes) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	f.calls = append(f.calls, q)
	if f.err != nil {
		return chartapi.Response{}, f.err
	}
	var out chartapi.Response
	for t := q.From; t.Before(q.To); t = t.Add(time.Minute) {
		if bs, ok := f.bars[t]; ok {
			out.Bars = append(out.Bars, bs)
		}
	}
	return out, nil
}

func confirmed(t time.Time, o, h, l, c string) chartapi.BarStatus {
	return chartapi.BarStatus{Time: t, Status: chartapi.StatusConfirmed, Bar: &chartapi.Bar{Open: o, High: h, Low: l, Close: c}}
}

func openRow(created time.Time) []predictions.PositionEventRow {
	return []predictions.PositionEventRow{{ID: 1, PositionID: 1, CreatedAt: created, Type: predictions.EventOpen, Symbol: "BINANCE:BTCUSDT", Side: "long", EntryKind: "market", Quantity: "1"}}
}

func TestReadMinutesStartsStrictlyAfterTheFirstEventAndEndsAtTheLastClosedMinute(t *testing.T) {
	src := &fakeMinutes{bars: map[time.Time]chartapi.BarStatus{}}
	for m := 0; m < 6; m++ {
		ts := at("12:00:00").Add(time.Duration(m) * time.Minute)
		src.bars[ts] = confirmed(ts, "100", "101", "99", "100")
	}
	src.bars[at("12:03:00")] = chartapi.BarStatus{Time: at("12:03:00"), Status: chartapi.StatusNoTrade}
	// Event at 12:01:00.000 exactly; now is 12:05:30, so 12:05 is still forming.
	in := ReadMinutes(context.Background(), src, openRow(at("12:01:00")), at("12:05:30"))
	var opens []string
	for _, m := range in.Minutes {
		opens = append(opens, m.Open.Format("15:04"))
	}
	// 12:01 is the event's own minute, 12:03 had no trade, 12:05 is still forming.
	if len(opens) != 2 || opens[0] != "12:02" || opens[1] != "12:04" {
		t.Errorf("minutes = %v, want [12:02 12:04]", opens)
	}
	if !in.Through.Equal(at("12:05:00")) || in.Stall != "" {
		t.Errorf("through %v stall %q", in.Through, in.Stall)
	}
	if len(src.calls) != 1 || src.calls[0].Venue != "binance" || src.calls[0].Symbol != "BTCUSDT" || src.calls[0].Interval != chartapi.Interval1m {
		t.Errorf("calls = %+v", src.calls)
	}
}

func TestReadMinutesStopsAtAMissingMinuteAndSaysWhy(t *testing.T) {
	src := &fakeMinutes{bars: map[time.Time]chartapi.BarStatus{
		at("12:02:00"): confirmed(at("12:02:00"), "1", "2", "1", "2"),
		at("12:04:00"): confirmed(at("12:04:00"), "1", "2", "1", "2"),
	}}
	in := ReadMinutes(context.Background(), src, openRow(at("12:01:10")), at("12:10:00"))
	if len(in.Minutes) != 1 || !in.Through.Equal(at("12:03:00")) || in.Stall == "" {
		t.Errorf("minutes %d through %v stall %q", len(in.Minutes), in.Through, in.Stall)
	}
}

func TestReadMinutesReportsAFailedRead(t *testing.T) {
	src := &fakeMinutes{err: errors.New("down")}
	in := ReadMinutes(context.Background(), src, openRow(at("12:01:10")), at("12:10:00"))
	if len(in.Minutes) != 0 || in.Stall == "" {
		t.Errorf("minutes %d stall %q", len(in.Minutes), in.Stall)
	}
}

func TestReadMinutesCapsTheSpan(t *testing.T) {
	src := &fakeMinutes{bars: map[time.Time]chartapi.BarStatus{}}
	in := ReadMinutes(context.Background(), src, openRow(at("12:01:10")), at("12:01:10").Add(30*24*time.Hour))
	if len(src.calls) == 0 || len(src.calls) > 15 || in.Stall == "" {
		t.Errorf("calls %d stall %q", len(src.calls), in.Stall)
	}
}

func TestReadMinutesRefusesAnUnroutedSymbol(t *testing.T) {
	rows := openRow(at("12:00:10"))
	rows[0].Symbol = "NASDAQ:AAPL"
	in := ReadMinutes(context.Background(), &fakeMinutes{}, rows, at("12:10:00"))
	if in.Stall == "" || len(in.Minutes) != 0 {
		t.Errorf("stall %q minutes %d", in.Stall, len(in.Minutes))
	}
}
