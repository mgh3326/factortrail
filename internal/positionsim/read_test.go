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

// The chart reads Upbit's 1h and 4h bars directly (hk 10410); a position is
// still simulated from minutes.
func TestReadMinutesAsksMinutesForUpbit(t *testing.T) {
	src := &fakeMinutes{}
	rows := openRow(at("12:01:00"))
	rows[0].Symbol = "UPBIT:BTCKRW"
	ReadMinutes(context.Background(), src, rows, at("20:05:30"))
	if len(src.calls) != 1 || src.calls[0].Venue != "upbit" || src.calls[0].Symbol != "KRW-BTC" || src.calls[0].Interval != chartapi.Interval1m {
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

func TestResumeMinutesReadsOnlyWhatIsNewAndEqualsAFullRead(t *testing.T) {
	src := &fakeMinutes{bars: map[time.Time]chartapi.BarStatus{}}
	for m := 0; m < 12; m++ {
		ts := at("12:00:00").Add(time.Duration(m) * time.Minute)
		src.bars[ts] = confirmed(ts, "100", "101", "99", "100")
	}
	rows := openRow(at("12:00:30"))
	first := ReadMinutes(context.Background(), src, rows, at("12:05:10"))
	if len(first.Minutes) != 4 || !first.Through.Equal(at("12:05:00")) || len(src.calls) != 1 {
		t.Fatalf("first read: %d minutes through %v, %d calls", len(first.Minutes), first.Through, len(src.calls))
	}
	// Same minute: nothing to ask.
	same := ResumeMinutes(context.Background(), src, rows, at("12:05:40"), first)
	if len(src.calls) != 1 || len(same.Minutes) != 4 {
		t.Errorf("same minute: %d calls, %d minutes", len(src.calls), len(same.Minutes))
	}
	// Later: one request, starting at prev.Through, and the same result as a full read.
	next := ResumeMinutes(context.Background(), src, rows, at("12:09:10"), first)
	if len(src.calls) != 2 || !src.calls[1].From.Equal(at("12:05:00")) {
		t.Fatalf("calls = %+v", src.calls)
	}
	full := ReadMinutes(context.Background(), src, rows, at("12:09:10"))
	if len(next.Minutes) != len(full.Minutes) || !next.Through.Equal(full.Through) || next.Stall != full.Stall {
		t.Errorf("resumed %d through %v, full %d through %v", len(next.Minutes), next.Through, len(full.Minutes), full.Through)
	}
	for i := range next.Minutes {
		if !next.Minutes[i].Open.Equal(full.Minutes[i].Open) || next.Minutes[i].C.Cmp(full.Minutes[i].C) != 0 {
			t.Errorf("minute %d differs", i)
		}
	}
	// prev is untouched: the earlier read still has its four minutes.
	if len(first.Minutes) != 4 || !first.Through.Equal(at("12:05:00")) {
		t.Errorf("prev changed: %d minutes through %v", len(first.Minutes), first.Through)
	}
}

func TestResumeMinutesAsksAgainForAMinuteThatWasMissing(t *testing.T) {
	src := &fakeMinutes{bars: map[time.Time]chartapi.BarStatus{
		at("12:01:00"): confirmed(at("12:01:00"), "1", "2", "1", "2"),
		at("12:03:00"): confirmed(at("12:03:00"), "1", "2", "1", "2"),
	}}
	rows := openRow(at("12:00:30"))
	first := ReadMinutes(context.Background(), src, rows, at("12:05:10"))
	if first.Stall == "" || !first.Through.Equal(at("12:02:00")) {
		t.Fatalf("first read: through %v stall %q", first.Through, first.Stall)
	}
	// The collector catches up on 12:02; the resumed read picks it up and goes on.
	src.bars[at("12:02:00")] = confirmed(at("12:02:00"), "1", "2", "1", "2")
	src.bars[at("12:04:00")] = confirmed(at("12:04:00"), "1", "2", "1", "2")
	next := ResumeMinutes(context.Background(), src, rows, at("12:05:10"), first)
	if next.Stall != "" || len(next.Minutes) != 4 || !next.Through.Equal(at("12:05:00")) {
		t.Errorf("resumed: %d minutes through %v stall %q", len(next.Minutes), next.Through, next.Stall)
	}
}
