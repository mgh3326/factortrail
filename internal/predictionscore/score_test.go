package predictionscore

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

var (
	open0 = time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC) // target bar 09:00-10:00Z
	after = open0.Add(time.Hour + time.Minute)
)

// fakeReader answers from a table keyed by open time.
type fakeReader struct {
	bars  map[time.Time]Lookup
	calls int
	asked []time.Time
}

func (f *fakeReader) TargetBars(_ context.Context, _ Symbol, _ string, opens []time.Time) map[time.Time]Lookup {
	f.calls++
	f.asked = append(f.asked, opens...)
	out := map[time.Time]Lookup{}
	for _, o := range opens {
		if l, ok := f.bars[o]; ok {
			out[o] = l
		}
	}
	return out
}

func bar(high, low, closing string) Lookup {
	return Lookup{Bar: Bar{OpenAt: open0, CloseAt: open0.Add(time.Hour), High: high, Low: low, Close: closing}}
}

func row(id int64, mode, kind, level, prob string) predictions.Row {
	return predictions.Row{
		ID: id, Mode: mode, Author: "claude", Symbol: "UPBIT:BTCKRW", TF: "1h", TargetBarOpenAt: open0,
		Kind: kind, Level: level, Probability: prob,
	}
}

func scoreOne(t *testing.T, r predictions.Row, l Lookup, now time.Time) Scored {
	t.Helper()
	rep := Score(context.Background(), &fakeReader{bars: map[time.Time]Lookup{open0: l}}, []predictions.Row{r}, now)
	return rep.Rows[0]
}

// Every kind, on each side of its boundary and exactly on it. The bar is
// high 110, low 90, close 100.
func TestEachKindAtItsBoundary(t *testing.T) {
	b := bar("110", "90", "100")
	for _, tc := range []struct {
		kind, level, want string
	}{
		{predictions.KindCloseAbove, "99.99", Hit},
		{predictions.KindCloseAbove, "100", Miss}, // equal is a miss
		{predictions.KindCloseAbove, "100.01", Miss},
		{predictions.KindCloseBelow, "100.01", Hit},
		{predictions.KindCloseBelow, "100", Miss}, // equal is a miss
		{predictions.KindCloseBelow, "99.99", Miss},
		{predictions.KindTouchAbove, "109.99", Hit},
		{predictions.KindTouchAbove, "110", Hit}, // equal is a hit
		{predictions.KindTouchAbove, "110.01", Miss},
		{predictions.KindTouchBelow, "90.01", Hit},
		{predictions.KindTouchBelow, "90", Hit}, // equal is a hit
		{predictions.KindTouchBelow, "89.99", Miss},
	} {
		got := scoreOne(t, row(1, predictions.ModeLive, tc.kind, tc.level, "0.5"), b, after)
		if got.Result != tc.want {
			t.Errorf("%s at %s = %s (%s), want %s", tc.kind, tc.level, got.Result, got.Reason, tc.want)
		}
		wantReason := ReasonConditionMet
		if tc.want == Miss {
			wantReason = ReasonConditionNotMet
		}
		if got.Reason != wantReason || got.TargetBar == nil || got.TargetBar.Close != "100" {
			t.Errorf("%s at %s: reason=%s bar=%+v", tc.kind, tc.level, got.Reason, got.TargetBar)
		}
	}
}

func TestPricesAreCompared_AsDecimalsNotText(t *testing.T) {
	// "9" > "10" as text; 9 < 10 as a number. And a 20-digit price keeps its last digit.
	got := scoreOne(t, row(1, predictions.ModeLive, predictions.KindCloseAbove, "10", "0.5"), bar("9", "9", "9"), after)
	if got.Result != Miss {
		t.Errorf("close 9 above 10 = %s, want miss", got.Result)
	}
	got = scoreOne(t, row(1, predictions.ModeLive, predictions.KindCloseAbove, "12345678901234567890.1", "0.5"), bar("1", "1", "12345678901234567890.2"), after)
	if got.Result != Hit {
		t.Errorf("close ...90.2 above ...90.1 = %s, want hit", got.Result)
	}
}

func TestPendingUntilTheTargetBarCloses(t *testing.T) {
	r := row(1, predictions.ModeLive, predictions.KindCloseAbove, "50", "0.5")
	reader := &fakeReader{bars: map[time.Time]Lookup{open0: bar("110", "90", "100")}}
	for _, tc := range []struct {
		now  time.Time
		want string
	}{
		{open0.Add(-time.Hour), Pending},
		{open0, Pending},
		{open0.Add(time.Hour - time.Nanosecond), Pending},
		{open0.Add(time.Hour), Hit}, // the bar that ends exactly now is closed
	} {
		got := Score(context.Background(), reader, []predictions.Row{r}, tc.now).Rows[0]
		if got.Result != tc.want {
			t.Errorf("now %s: %s, want %s", tc.now.Format(time.RFC3339Nano), got.Result, tc.want)
		}
		if tc.want == Pending && (got.Reason != ReasonTargetBarOpen || got.TargetBar != nil) {
			t.Errorf("pending carries reason %q bar %v", got.Reason, got.TargetBar)
		}
	}
	// A pending row never reaches the reader.
	reader.calls = 0
	Score(context.Background(), reader, []predictions.Row{r}, open0)
	if reader.calls != 0 {
		t.Errorf("reader called %d times for a pending row", reader.calls)
	}
}

func TestUnknownIsNeverAMiss(t *testing.T) {
	r := row(1, predictions.ModeLive, predictions.KindCloseAbove, "50", "0.5")
	for name, tc := range map[string]struct {
		lookup func() map[time.Time]Lookup
		reason string
	}{
		"bar absent from the answer": {func() map[time.Time]Lookup { return nil }, ReasonBarMissing},
		"source has no such bar":     {func() map[time.Time]Lookup { return map[time.Time]Lookup{open0: {Err: ErrBarMissing}} }, ReasonBarMissing},
		"row without prices":         {func() map[time.Time]Lookup { return map[time.Time]Lookup{open0: {Err: ErrCoverageUnknown}} }, ReasonCoverageUnknown},
		"source not configured":      {func() map[time.Time]Lookup { return map[time.Time]Lookup{open0: {Err: ErrNotConfigured}} }, ReasonNotConfigured},
		"read failed":                {func() map[time.Time]Lookup { return map[time.Time]Lookup{open0: {Err: errors.New("boom")}} }, ReasonSourceError},
		"unparseable price":          {func() map[time.Time]Lookup { return map[time.Time]Lookup{open0: bar("x", "1", "2")} }, ReasonCoverageUnknown},
	} {
		got := Score(context.Background(), &fakeReader{bars: tc.lookup()}, []predictions.Row{r}, after)
		if got.Rows[0].Result != Unknown || got.Rows[0].Reason != tc.reason {
			t.Errorf("%s: %s/%s, want unknown/%s", name, got.Rows[0].Result, got.Rows[0].Reason, tc.reason)
		}
		a := got.Aggregates[0]
		if a.Misses != 0 || a.Unknown != 1 || a.HitRate != nil || a.Brier != nil {
			t.Errorf("%s: aggregate = %+v, want one unknown and no rate", name, a)
		}
	}
	nilReader := Score(context.Background(), nil, []predictions.Row{r}, after)
	if nilReader.Rows[0].Result != Unknown {
		t.Errorf("nil reader: %s, want unknown", nilReader.Rows[0].Result)
	}
	bad := r
	bad.Symbol = "KRX:005930"
	if got := Score(context.Background(), &fakeReader{}, []predictions.Row{bad}, after).Rows[0]; got.Result != Unknown {
		t.Errorf("unsupported symbol: %s, want unknown", got.Result)
	}
}

func TestPartialBarOnlyProvesATouch(t *testing.T) {
	partial := Lookup{Bar: Bar{High: "110", Low: "90", Close: "100", Partial: true}}
	for _, tc := range []struct{ kind, level, want string }{
		{predictions.KindTouchAbove, "105", Hit},     // seen in the minutes we hold
		{predictions.KindTouchBelow, "95", Hit},      // likewise
		{predictions.KindTouchAbove, "120", Unknown}, // a missing minute may have reached it
		{predictions.KindTouchBelow, "80", Unknown},
		{predictions.KindCloseAbove, "50", Unknown}, // the last minute is the close
		{predictions.KindCloseBelow, "150", Unknown},
	} {
		got := scoreOne(t, row(1, predictions.ModeLive, tc.kind, tc.level, "0.5"), partial, after)
		if got.Result != tc.want {
			t.Errorf("partial %s %s = %s, want %s", tc.kind, tc.level, got.Result, tc.want)
		}
	}
}

func near(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	// Aggregates are rounded to six decimals.
	if got == nil || math.Abs(*got-want) > 5e-7 {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

// A fixed set: live has two hits, one miss, one pending and one unknown;
// blind has one hit and one miss. Live and blind stay in separate rows.
func TestAggregatesOnAFixedSet(t *testing.T) {
	o1, o2, o3, o4, o5 := open0, open0.Add(time.Hour), open0.Add(2*time.Hour), open0.Add(3*time.Hour), open0.Add(4*time.Hour)
	at := func(o time.Time, high, low, closing string) Lookup {
		return Lookup{Bar: Bar{OpenAt: o, CloseAt: o.Add(time.Hour), High: high, Low: low, Close: closing}}
	}
	reader := &fakeReader{bars: map[time.Time]Lookup{
		o1: at(o1, "110", "90", "100"),
		o2: at(o2, "110", "90", "100"),
		o3: at(o3, "110", "90", "100"),
		o4: {Err: ErrBarMissing},
	}}
	mk := func(id int64, mode string, open time.Time, kind, level, prob string) predictions.Row {
		r := row(id, mode, kind, level, prob)
		r.TargetBarOpenAt = open
		return r
	}
	now := o5.Add(30 * time.Minute) // o5 is the bar still open
	rows := []predictions.Row{
		mk(1, predictions.ModeLive, o1, predictions.KindCloseAbove, "95", "0.8"),   // hit
		mk(2, predictions.ModeLive, o2, predictions.KindCloseAbove, "95", "0.6"),   // hit
		mk(3, predictions.ModeLive, o3, predictions.KindCloseAbove, "105", "0.7"),  // miss
		mk(4, predictions.ModeLive, o4, predictions.KindCloseAbove, "95", "0.9"),   // unknown
		mk(5, predictions.ModeLive, o5, predictions.KindCloseAbove, "95", "0.5"),   // pending
		mk(6, predictions.ModeBlind, o1, predictions.KindTouchBelow, "95", "0.4"),  // hit
		mk(7, predictions.ModeBlind, o2, predictions.KindTouchAbove, "120", "0.2"), // miss
	}
	rep := Score(context.Background(), reader, rows, now)
	want := []string{Hit, Hit, Miss, Unknown, Pending, Hit, Miss}
	for i, w := range want {
		if rep.Rows[i].Result != w || rep.Rows[i].ID != rows[i].ID {
			t.Errorf("row %d = %d/%s, want %d/%s", i, rep.Rows[i].ID, rep.Rows[i].Result, rows[i].ID, w)
		}
	}
	if len(rep.Aggregates) != 2 {
		t.Fatalf("aggregates = %+v, want blind and live apart", rep.Aggregates)
	}
	blind, live := rep.Aggregates[0], rep.Aggregates[1]
	if blind.Mode != predictions.ModeBlind || live.Mode != predictions.ModeLive {
		t.Fatalf("order = %s, %s", blind.Mode, live.Mode)
	}
	if live.Count != 5 || live.Hits != 2 || live.Misses != 1 || live.Pending != 1 || live.Unknown != 1 {
		t.Errorf("live = %+v", live)
	}
	near(t, "live hit rate", live.HitRate, 2.0/3)
	// (0.8+0.6+0.7+0.9+0.5)/5
	if math.Abs(live.AvgProbability-0.7) > 1e-9 {
		t.Errorf("live avg probability = %v, want 0.7", live.AvgProbability)
	}
	// ((1-.8)^2 + (1-.6)^2 + (0-.7)^2) / 3 = (0.04+0.16+0.49)/3
	near(t, "live brier", live.Brier, 0.69/3)
	if blind.Count != 2 || blind.Hits != 1 || blind.Misses != 1 || blind.Pending != 0 || blind.Unknown != 0 {
		t.Errorf("blind = %+v", blind)
	}
	near(t, "blind hit rate", blind.HitRate, 0.5)
	if math.Abs(blind.AvgProbability-0.3) > 1e-9 {
		t.Errorf("blind avg probability = %v, want 0.3", blind.AvgProbability)
	}
	// ((1-.4)^2 + (0-.2)^2) / 2 = (0.36+0.04)/2
	near(t, "blind brier", blind.Brier, 0.2)
	// One read per symbol and timeframe, for the closed target bars only.
	if reader.calls != 1 || len(reader.asked) != 4 {
		t.Errorf("reader calls=%d asked=%v, want one call for four distinct bars", reader.calls, reader.asked)
	}
}

func TestAggregatesSplitByAuthorSymbolAndTimeframe(t *testing.T) {
	reader := &fakeReader{bars: map[time.Time]Lookup{open0: bar("110", "90", "100")}}
	a := row(1, predictions.ModeLive, predictions.KindCloseAbove, "50", "0.5")
	b := a
	b.ID, b.Author = 2, "codex"
	c := a
	c.ID, c.Symbol = 3, "BINANCE:BTCUSDT"
	d := a
	d.ID, d.TF = 4, "15m"
	rep := Score(context.Background(), reader, []predictions.Row{a, b, c, d}, after)
	if len(rep.Aggregates) != 4 {
		t.Errorf("aggregates = %d, want 4", len(rep.Aggregates))
	}
}

func TestSymbols(t *testing.T) {
	for in, want := range map[string]Symbol{
		"UPBIT:BTCKRW":    {Exchange: "UPBIT", Ticker: "BTCKRW", ATSymbol: "KRW-BTC"},
		"UPBIT:ETHUSDT":   {Exchange: "UPBIT", Ticker: "ETHUSDT", ATSymbol: "USDT-ETH"},
		"BINANCE:BTCUSDT": {Exchange: "BINANCE", Ticker: "BTCUSDT"},
	} {
		got, err := ParseSymbol(in)
		if err != nil || got != want {
			t.Errorf("ParseSymbol(%q) = %+v, %v", in, got, err)
		}
	}
	for _, in := range []string{"KRX:005930", "BTCKRW", "UPBIT:BTC", "BINANCE:BTC", "UPBIT:btckrw"} {
		if _, err := ParseSymbol(in); err == nil {
			t.Errorf("ParseSymbol(%q) accepted", in)
		}
	}
	for _, tc := range []struct{ market, symbol, want string }{
		{"upbit", "KRW-BTC", "UPBIT:BTCKRW"},
		{"upbit", "BTCKRW", ""},
		{"binance", "BTCUSDT", "BINANCE:BTCUSDT"},
		{"binance", "BTC", ""},
		{"kr", "005930", ""},
	} {
		if got := BoardSymbol(tc.market, tc.symbol); got != tc.want {
			t.Errorf("BoardSymbol(%s, %s) = %q, want %q", tc.market, tc.symbol, got, tc.want)
		}
	}
}

func TestPredictionSymbols(t *testing.T) {
	for _, tc := range []struct {
		input string
		valid bool
	}{
		{"KRX:005930", true}, {"KRX:0167A0", true}, {"NASDAQ:NVDA", true},
		{"NYSE:KO", true}, {"AMEX:SPY", true}, {"NYSE:BRK.B", true},
		{"UPBIT:BTCKRW", true}, {"BINANCE:BTCUSDT", true},
		{"KRX:5930", false}, {"KRW-BTC", false}, {"NASDAQ:", false}, {"NYSE:.KO", false},
	} {
		sym, err := ParsePredictionSymbol(tc.input)
		if (err == nil) != tc.valid || tc.valid && sym.Exchange+":"+sym.Ticker != tc.input {
			t.Errorf("%s: %+v, %v", tc.input, sym, err)
		}
	}
}

type stockSource func(context.Context, chartseries.Request) (chartseries.Result, error)

func (s stockSource) ReadChart(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
	return s(ctx, q)
}

func TestStockDailyResults(t *testing.T) {
	day := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC) // Friday
	end := day.Add(11 * time.Hour)
	r := row(1, predictions.ModeLive, predictions.KindCloseAbove, "100", "0.6")
	r.Symbol, r.TF, r.TargetBarOpenAt = "KRX:005930", "1d", day
	full := chartseries.Bar{Row: chartseries.Row{Venue: "KRX", At: day.In(kst), Open: "99", High: "110", Low: "90", Close: "105"}, End: end, Complete: true}
	midnight := full
	midnight.At = day.Add(-9 * time.Hour)
	partial := full
	partial.Complete = false
	miss := full
	miss.Close = "100"
	other := full
	other.At = day.Add(-10 * time.Hour)
	for _, tc := range []struct {
		name           string
		now            time.Time
		bars           []chartseries.Bar
		err            error
		result, reason string
	}{
		{"before end", end.Add(-time.Second), nil, nil, Pending, ReasonTargetBarOpen},
		{"no source", end, nil, nil, Unknown, ReasonNotConfigured},
		{"error", end, nil, errors.New("read"), Unknown, ReasonSourceError},
		{"unavailable", end, nil, chartseries.ErrStoredUnavailable, Unknown, ReasonSourceError},
		{"KST midnight", end, []chartseries.Bar{midnight}, nil, Hit, ReasonConditionMet},
		{"09 KST hit", end, []chartseries.Bar{full}, nil, Hit, ReasonConditionMet},
		{"equal miss", end, []chartseries.Bar{miss}, nil, Miss, ReasonConditionNotMet},
		{"duplicate", end, []chartseries.Bar{midnight, full}, nil, Unknown, ReasonCoverageUnknown},
		{"incomplete", end, []chartseries.Bar{partial}, nil, Unknown, ReasonCoverageUnknown},
		{"mixed", end, []chartseries.Bar{full, partial}, nil, Unknown, ReasonCoverageUnknown},
		{"Saturday 10 KST", day.Add(25 * time.Hour), nil, nil, Pending, ReasonTargetBarNotStored},
		{"before deadline", end.Add(24*time.Hour - time.Second), []chartseries.Bar{other}, nil, Pending, ReasonTargetBarNotStored},
		{"deadline", end.Add(24 * time.Hour), nil, nil, Unknown, ReasonBarMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := Reader{}
			calls := 0
			if tc.name != "no source" {
				reader.Stored = stockSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
					calls++
					if q.Market != "kr" || q.Symbol != "005930" || q.TF != "1d" || !q.AsOf.Equal(end) {
						t.Fatalf("request = %+v", q)
					}
					return chartseries.Result{Bars: tc.bars}, tc.err
				})
			}
			got := Score(context.Background(), reader, []predictions.Row{r}, tc.now).Rows[0]
			if got.Result != tc.result || got.Reason != tc.reason || calls > 1 || tc.now.Before(end) && calls != 0 {
				t.Fatalf("got %s %s (%d reads)", got.Result, got.Reason, calls)
			}
		})
	}
}

func TestStockScoresGroupDatesAndKeepPendingAndUnknown(t *testing.T) {
	day := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	var rows []predictions.Row
	for i := range 3 {
		r := row(int64(i+1), predictions.ModeLive, predictions.KindCloseAbove, "100", "0.6")
		r.Symbol, r.TF, r.TargetBarOpenAt = "KRX:005930", "1d", day.AddDate(0, 0, i)
		rows = append(rows, r)
	}
	reader := &fakeReader{bars: map[time.Time]Lookup{day: bar("110", "90", "105")}}
	rep := Score(context.Background(), reader, rows, day.Add(73*time.Hour))
	a := rep.Aggregates[0]
	if reader.calls != 1 || len(reader.asked) != 3 || a.Count != 3 || a.Hits != 1 || a.Pending != 1 || a.Unknown != 1 || a.Misses != 0 || a.HitRate == nil || *a.HitRate != 1 {
		t.Fatalf("reader=%+v aggregate=%+v", reader, a)
	}
}
