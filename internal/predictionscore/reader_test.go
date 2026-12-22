package predictionscore

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
)

type fakeBars struct {
	pages func(*autotrader.GetBarsParams) autotrader.Result
	err   error
	calls []autotrader.GetBarsParams
}

func (f *fakeBars) GetBars(_ context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
	f.calls = append(f.calls, *q)
	if f.err != nil {
		return nil, f.err
	}
	return f.pages(q), nil
}

func atRow(open time.Time, high, low, closing string, extra map[string]any) map[string]any {
	row := map[string]any{
		"symbol": "KRW-BTC", "market": "crypto", "time": open.Format(time.RFC3339),
		"open_price": "100", "high_price": high, "low_price": low, "close_price": closing,
		"quantity": "1", "currency": "KRW", "unit": "base_asset", "source": "synthetic", "venue": "upbit",
		"adjusted": false, "missing_reason": nil, "basis": "inference",
	}
	for k, v := range extra {
		row[k] = v
	}
	return row
}

func atPage(next any, rows ...map[string]any) autotrader.Result {
	data := make([]any, len(rows))
	for i, r := range rows {
		data[i] = r
	}
	return autotrader.Result{"data": data, "next_cursor": next, "unknowns": []any{}}
}

func TestUpbitTargetBarsReadsOneWindowAndClassifiesRows(t *testing.T) {
	t1, t2, t3, t4 := open0, open0.Add(time.Hour), open0.Add(2*time.Hour), open0.Add(3*time.Hour)
	at := &fakeBars{pages: func(*autotrader.GetBarsParams) autotrader.Result {
		return atPage(nil,
			atRow(t1, "110", "90", "100", nil),
			atRow(t2, "", "", "", map[string]any{"open_price": nil, "high_price": nil, "low_price": nil, "close_price": nil, "missing_reason": "missing_data"}),
			atRow(t3, "110", "90", "100", map[string]any{"coverage_reason": "collection_unproven"}),
			// t4 has no row at all.
			atRow(open0.Add(-time.Hour), "1", "1", "1", nil), // not asked for
		)
	}}
	got := Reader{AT: at}.TargetBars(context.Background(), Symbol{Exchange: "UPBIT", Ticker: "BTCKRW", ATSymbol: "KRW-BTC"}, "1h", []time.Time{t1, t2, t3, t4})
	if len(at.calls) != 1 {
		t.Fatalf("get_bars calls = %d, want one for the whole window", len(at.calls))
	}
	q := at.calls[0]
	if q.Symbol != "KRW-BTC" || string(*q.Market) != "crypto" || string(q.Tf) != "1h" {
		t.Errorf("query = %+v", q)
	}
	if !q.From.Time.Equal(time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)) || !q.To.Time.Equal(time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("date range = %s .. %s", q.From.Time, q.To.Time)
	}
	if l := got[t1]; l.Err != nil || l.Bar.High != "110" || l.Bar.Close != "100" || l.Bar.Partial || !l.Bar.CloseAt.Equal(t1.Add(time.Hour)) {
		t.Errorf("t1 = %+v", l)
	}
	if !errors.Is(got[t2].Err, ErrCoverageUnknown) {
		t.Errorf("t2 = %+v, want coverage unknown", got[t2])
	}
	if l := got[t3]; l.Err != nil || !l.Bar.Partial {
		t.Errorf("t3 = %+v, want a partial bar", l)
	}
	if !errors.Is(got[t4].Err, ErrBarMissing) {
		t.Errorf("t4 = %+v, want missing", got[t4])
	}
}

func TestUpbitDateRangeCoversTheUTCAndKSTDayOfTheBar(t *testing.T) {
	// 20:00Z is 05:00 KST the next day: a reader that filters by either calendar finds the bar.
	open := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
	at := &fakeBars{pages: func(*autotrader.GetBarsParams) autotrader.Result { return atPage(nil, atRow(open, "2", "1", "2", nil)) }}
	got := Reader{AT: at}.TargetBars(context.Background(), Symbol{Exchange: "UPBIT", ATSymbol: "KRW-BTC"}, "1h", []time.Time{open})
	q := at.calls[0]
	if q.From.Time.Format("2006-01-02") != "2026-12-13" || q.To.Time.Format("2006-01-02") != "2026-12-14" {
		t.Errorf("range = %s .. %s, want 12-13 .. 12-14", q.From.Time.Format("2006-01-02"), q.To.Time.Format("2006-01-02"))
	}
	if got[open].Err != nil {
		t.Errorf("bar not found: %+v", got[open])
	}
}

func TestUpbitFollowsCursorsAndSplitsFarApartTargets(t *testing.T) {
	far := open0.AddDate(0, 0, -40)
	at := &fakeBars{pages: func(q *autotrader.GetBarsParams) autotrader.Result {
		if q.Cursor == nil && q.From.Time.Equal(time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)) {
			return atPage("c2", atRow(open0.Add(-time.Hour), "1", "1", "1", nil))
		}
		if q.Cursor != nil {
			return atPage(nil, atRow(open0, "110", "90", "100", nil))
		}
		return atPage(nil, atRow(far, "5", "4", "5", nil))
	}}
	got := Reader{AT: at}.TargetBars(context.Background(), Symbol{Exchange: "UPBIT", ATSymbol: "KRW-BTC"}, "1h", []time.Time{far, open0})
	if len(at.calls) != 3 {
		t.Fatalf("calls = %d, want 2 windows with a cursor follow-up in one", len(at.calls))
	}
	if got[open0].Err != nil || got[far].Err != nil {
		t.Errorf("got = %+v", got)
	}
}

func TestUpbitReadFailureAndMissingSource(t *testing.T) {
	sym := Symbol{Exchange: "UPBIT", ATSymbol: "KRW-BTC"}
	got := Reader{AT: &fakeBars{err: errors.New("down")}}.TargetBars(context.Background(), sym, "1h", []time.Time{open0})
	if err := got[open0].Err; err == nil || errors.Is(err, ErrBarMissing) || errors.Is(err, ErrNotConfigured) {
		t.Errorf("failed read = %v, want a source error", err)
	}
	got = Reader{}.TargetBars(context.Background(), sym, "1h", []time.Time{open0})
	if !errors.Is(got[open0].Err, ErrNotConfigured) {
		t.Errorf("no AT = %v", got[open0].Err)
	}
	got = Reader{}.TargetBars(context.Background(), Symbol{Exchange: "BINANCE", Ticker: "BTCUSDT"}, "1h", []time.Time{open0})
	if !errors.Is(got[open0].Err, ErrNotConfigured) {
		t.Errorf("no klines = %v", got[open0].Err)
	}
	endless := &fakeBars{pages: func(*autotrader.GetBarsParams) autotrader.Result { return atPage("again") }}
	got = Reader{AT: endless}.TargetBars(context.Background(), sym, "1h", []time.Time{open0})
	if err := got[open0].Err; err == nil || errors.Is(err, ErrBarMissing) {
		t.Errorf("endless cursor = %v, want a source error, not a missing bar", err)
	}
}

type fakeKlines struct {
	// history is every kline of the symbol, oldest first.
	history []binancepublic.Kline
	err     error
	cutoffs []time.Time
}

func (f *fakeKlines) ClosedUntil(_ context.Context, _, _ string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	f.cutoffs = append(f.cutoffs, cutoff)
	if f.err != nil {
		return nil, f.err
	}
	var closed []binancepublic.Kline
	for _, k := range f.history {
		if !k.Close.After(cutoff) {
			closed = append(closed, k)
		}
	}
	if len(closed) > count {
		closed = closed[len(closed)-count:]
	}
	return closed, nil
}

func kline(open time.Time, h, l, c string) binancepublic.Kline {
	return binancepublic.Kline{Open: open, Close: open.Add(time.Hour), H: h, L: l, C: c, O: "1", BaseVolume: "1"}
}

func TestBinanceTargetBars(t *testing.T) {
	sym := Symbol{Exchange: "BINANCE", Ticker: "BTCUSDT"}
	k := &fakeKlines{history: []binancepublic.Kline{
		kline(open0.Add(-2*time.Hour), "7", "6", "7"),
		kline(open0, "110", "90", "100"),
		// the bar at open0+1h is absent: a gap
		kline(open0.Add(2*time.Hour), "8", "7", "8"),
	}}
	gap := open0.Add(time.Hour)
	before := open0.Add(-10 * time.Hour) // before the symbol's first kline
	got := Reader{Klines: k}.TargetBars(context.Background(), sym, "1h", []time.Time{open0, gap, before, open0.Add(2 * time.Hour)})
	if l := got[open0]; l.Err != nil || l.Bar.High != "110" || l.Bar.Low != "90" || l.Bar.Close != "100" {
		t.Errorf("open0 = %+v", l)
	}
	if got[open0.Add(2*time.Hour)].Err != nil {
		t.Errorf("newest = %+v", got[open0.Add(2*time.Hour)])
	}
	for name, o := range map[string]time.Time{"gap": gap, "before history": before} {
		if !errors.Is(got[o].Err, ErrBarMissing) {
			t.Errorf("%s = %+v, want missing", name, got[o])
		}
	}
	if len(k.cutoffs) != 1 || !k.cutoffs[0].Equal(open0.Add(3*time.Hour)) {
		t.Errorf("cutoffs = %v, want one read ending with the newest target bar", k.cutoffs)
	}
	failing := Reader{Klines: &fakeKlines{err: binancepublic.ErrUnavailable}}.TargetBars(context.Background(), sym, "1h", []time.Time{open0})
	if err := failing[open0].Err; err == nil || errors.Is(err, ErrBarMissing) {
		t.Errorf("failed read = %v, want a source error", err)
	}
}

// Targets further apart than one read of 500 bars take more reads, newest first.
func TestBinanceReadsFurtherBackInRounds(t *testing.T) {
	var history []binancepublic.Kline
	for i := 0; i < 1200; i++ {
		history = append(history, kline(open0.Add(time.Duration(i-1200)*time.Hour), "2", "1", fmt.Sprint(i)))
	}
	k := &fakeKlines{history: history}
	old, recent := history[100].Open, history[1100].Open
	got := Reader{Klines: k}.TargetBars(context.Background(), Symbol{Exchange: "BINANCE", Ticker: "BTCUSDT"}, "1h", []time.Time{old, recent})
	if got[old].Err != nil || got[old].Bar.Close != "100" || got[recent].Err != nil || got[recent].Bar.Close != "1100" {
		t.Errorf("got = %+v / %+v", got[old], got[recent])
	}
	if len(k.cutoffs) != 2 {
		t.Errorf("reads = %d, want 2 (one ending at the newest target, one at the older)", len(k.cutoffs))
	}
}

func TestUnavailableUpbitEnvelopeIsReadError(t *testing.T) {
	at := &fakeBars{pages: func(*autotrader.GetBarsParams) autotrader.Result {
		result := atPage(nil)
		result["unknowns"] = []autotrader.MinutesUnknown{{Field: "data", Reason: "unavailable"}}
		return result
	}}
	sym := Symbol{Exchange: "UPBIT", ATSymbol: "KRW-BTC"}
	got := Reader{AT: at}.TargetBars(context.Background(), sym, "1h", []time.Time{open0})
	if got[open0].Err != errRead {
		t.Fatalf("lookup error = %v, want %v", got[open0].Err, errRead)
	}
}

func TestUnreadUpbitWindowFailsOnlyItsOpens(t *testing.T) {
	first, last := open0, open0.AddDate(0, 0, 40)
	sym := Symbol{Exchange: "UPBIT", ATSymbol: "KRW-BTC"}
	for _, reason := range []string{"incomplete_evidence", "unavailable"} {
		for _, tc := range []struct {
			name         string
			good, failed time.Time
		}{
			{name: "failed window last", good: first, failed: last},
			{name: "failed window first", good: last, failed: first},
		} {
			t.Run(reason+"/"+tc.name, func(t *testing.T) {
				at := &fakeBars{pages: func(q *autotrader.GetBarsParams) autotrader.Result {
					if q.From.Time.Equal(dateOf(tc.good)) {
						return atPage(nil, atRow(tc.good, "110", "90", "100", nil))
					}
					result := atPage(nil)
					result["unknowns"] = []autotrader.MinutesUnknown{{Field: "data", Reason: reason}}
					return result
				}}
				failedSecond := tc.failed.Add(time.Hour)
				got := Reader{AT: at}.TargetBars(context.Background(), sym, "1h", []time.Time{tc.good, tc.failed, failedSecond})
				if len(at.calls) != 2 || got[tc.good].Err != nil || got[tc.good].Bar.Close != "100" ||
					got[tc.failed].Err != errRead || got[failedSecond].Err != errRead {
					t.Fatalf("calls = %d, lookups = %+v", len(at.calls), got)
				}
			})
		}
	}
}

func TestUpbitTargetBarsRequiresVenueForRequestedOpens(t *testing.T) {
	second := open0.Add(time.Hour)
	at := &fakeBars{pages: func(*autotrader.GetBarsParams) autotrader.Result {
		return atPage(nil, atRow(open0, "110", "90", "100", nil), atRow(second, "110", "90", "100", map[string]any{"venue": nil}))
	}}
	sym := Symbol{Exchange: "UPBIT", ATSymbol: "KRW-BTC"}
	got := Reader{AT: at}.TargetBars(context.Background(), sym, "1h", []time.Time{open0, second})
	if got[open0].Err != nil || got[open0].Bar.Close != "100" || got[second].Err != errRead {
		t.Fatalf("only the unattributed target should be unread: %+v", got)
	}
}

func TestUpbit15mScoringPaginatesTwoDenseVenues(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	step := 15 * time.Minute
	opens := []time.Time{start, start.AddDate(0, 0, 28)}
	at := &fakeBars{pages: func(q *autotrader.GetBarsParams) autotrader.Result {
		const venues = 2
		const barsPerDay = 24 * 4
		first := q.From.Time.Add(-9 * time.Hour)
		count := (int(q.To.Time.Sub(q.From.Time)/(24*time.Hour)) + 1) * barsPerDay * venues
		offset := 0
		if q.Cursor != nil {
			_, _ = fmt.Sscan(*q.Cursor, &offset)
		}
		end := min(count, offset+*q.Limit)
		rows := make([]map[string]any, 0, end-offset)
		for i := offset; i < end; i++ {
			venue := "upbit"
			if i%venues == 1 {
				venue = "binance"
			}
			rows = append(rows, atRow(first.Add(time.Duration(i/venues)*step), "110", "90", "100", map[string]any{"venue": venue}))
		}
		if end < count {
			return atPage(fmt.Sprint(end), rows...)
		}
		return atPage(nil, rows...)
	}}
	sym := Symbol{Exchange: "UPBIT", ATSymbol: "KRW-BTC"}
	got := Reader{AT: at}.TargetBars(context.Background(), sym, "15m", opens)
	for _, open := range opens {
		if got[open].Err != nil || !got[open].Bar.OpenAt.Equal(open) {
			t.Errorf("%v: got %+v, want Upbit bar", open, got[open])
		}
	}
}
