package board

import (
	"context"
	"fmt"
	"html"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/collectionusage"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
)

func TestPatternStateGroups(t *testing.T) {
	for _, tc := range []struct {
		group    string
		patterns []jPattern
	}{
		{"active", []jPattern{
			{State: chartseries.PatForming}, {State: chartseries.PatTouched},
			{State: chartseries.PatWaitingBreakout}, {State: chartseries.PatBreakTouch},
			{State: chartseries.PatBreakClose}, {Retest: "pending"},
		}},
		{"ended", []jPattern{
			{State: chartseries.PatConfirmed}, {State: chartseries.PatStopped},
			{State: chartseries.PatMinHit}, {State: chartseries.PatRetestUnfilled, Retest: "unfilled"},
			{State: chartseries.PatRetestFilled, Retest: "filled"},
		}},
		{"rejected", []jPattern{
			{State: chartseries.PatRejectedV}, {State: chartseries.PatRejectedHandle},
		}},
	} {
		for _, p := range tc.patterns {
			if got := patternStateGroup(patternCandidate{Pattern: p}); got != tc.group {
				t.Errorf("state %q, retest %q: got %q, want %q", p.State, p.Retest, got, tc.group)
			}
		}
	}
}

func TestPatternsRouteFiltersAndSortsChartCandidates(t *testing.T) {
	h, srv, _, _ := binanceZones(t)
	now := zoneStart.Add(2*time.Hour + time.Minute)
	group := patternGroup{"binance", "1h"}
	scan := patternScan{ReadAt: now}
	for _, tc := range []struct {
		symbol, kind, state string
		neck                int64
	}{
		{"ENDED", chartseries.PatternDoubleBottom, chartseries.PatHeld, 101},
		{"FAR", chartseries.PatternDoubleTop, chartseries.PatTouched, 104},
		{"REJECTED", chartseries.PatternCup, chartseries.PatRejectedV, 100},
		{"NEAR", chartseries.PatternCup, chartseries.PatBreakClose, 98},
	} {
		d := &chartData{Market: "binance", TF: "1h", StepSec: 3600, Currency: "USDT",
			Bars: []jBar{{T: zoneStart.Add(time.Hour).Unix(), end: zoneStart.Add(2 * time.Hour),
				follows: true, S: "ok", O: "100", H: "101", L: "99", C: "100"}},
			Patterns: []jPattern{{Kind: tc.kind, State: tc.state, FormedT: zoneStart.Add(time.Hour).Unix(),
				Neck: big.NewRat(tc.neck, 1).FloatString(0), neckline: big.NewRat(tc.neck, 1)}},
		}
		if tc.symbol == "NEAR" {
			d.Patterns[0].Stop, d.Patterns[0].Min, d.Patterns[0].Max = "95", "110", "120"
		}
		rows, dropped := openPatterns(d, patternCandidate{Market: "binance", Symbol: tc.symbol, Name: tc.symbol + " name", TF: "1h"}, newestClose(d), now)
		if len(rows) != 1 || dropped != 0 {
			t.Fatalf("%s: rows %v, dropped %d", tc.symbol, rows, dropped)
		}
		scan.Patterns = append(scan.Patterns, rows...)
	}
	_, err := srv.patterns.scans.Get(context.Background(), group, func(context.Context) (patternScan, error) { return scan, nil })
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"", []string{"NEAR", "FAR", "ENDED"}},
		{"&state=active", []string{"NEAR", "FAR"}},
		{"&state=ended", []string{"ENDED"}},
		{"&state=rejected", []string{"REJECTED"}},
		{"&kind=cup_handle", []string{"NEAR"}},
		{"&kind=double_top&state=ended", nil},
	} {
		body := request(t, h, "GET", "/patterns?market=binance&tf=1h"+tc.query, false, 200)
		candidates := section(t, body, "패턴 후보")
		var got []string
		for _, row := range strings.Split(candidates, "</tr>") {
			for _, sym := range []string{"NEAR", "FAR", "ENDED", "REJECTED"} {
				if strings.Contains(row, ">"+sym+" 1h 차트</a>") {
					got = append(got, sym)
				}
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q: got %v, want %v", tc.query, got, tc.want)
		}
		if tc.query == "" {
			for _, want := range []string{"NEAR name", "-2.00%", "+4.00%", "손절 95, 1차 110, 2차 120",
				"01-02 10:00 KST", ">98</td>", "/symbol/chart?market=binance&symbol=NEAR&tf=1h"} {
				if !strings.Contains(html.UnescapeString(candidates), want) {
					t.Errorf("missing %q in candidates", want)
				}
			}
		}
	}
}

type fakePatternUniverse map[string][]PatternUniverseRow

func (f fakePatternUniverse) ReadPatternUniverse(_ context.Context, market string) ([]PatternUniverseRow, error) {
	return f[market], nil
}

func TestPatternsRouteScansSupportedGroupsAndShowsUnreadableSymbols(t *testing.T) {
	zoneClock(t, zoneStart.Add(14*time.Hour+30*time.Minute))
	feed := &zoneFeed{fail: map[string]bool{"SOLUSDT": true}}
	universe := fakePatternUniverse{
		"kr": {{Symbol: "005930", AverageValue: "3000000000", Bars: 20}, {Symbol: "KRLOW", AverageValue: "2999999999", Bars: 20}},
		"us": {{Symbol: "AAPL", AverageValue: "50000000", Bars: 20}, {Symbol: "USLOW", AverageValue: "49999999.99", Bars: 20}},
	}
	h, err := New(&fixture{}, WithPatternUniverse(universe),
		WithBinance(&fakeBinance{klines: binancepublic.NewWithTransport(roundTrip(feed.roundTrip))}))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/patterns", false, 200)
	sources := section(t, body, "대상과 조회 시각")
	for _, want := range []string{
		"국내 주식</th><td>1d", "미국 주식</th><td>1d",
		"바이낸스 현물</th><td>1h", "바이낸스 현물</th><td>1d",
	} {
		if !strings.Contains(sources, want) {
			t.Errorf("missing group %q", want)
		}
	}
	failures := failureRows(t, body)
	if !lineWith(failures, "SOLUSDT", "바이낸스 현물 봉을 불러오지 못했습니다") ||
		!lineWith(failures, "005930", "국내 주식") || !lineWith(failures, "AAPL", "미국 주식") {
		t.Errorf("missing reason rows: %v", failures)
	}
	if lineWith(failures, "KRLOW") || lineWith(failures, "USLOW") {
		t.Errorf("read a symbol below threshold: %v", failures)
	}
	request(t, h, "GET", "/patterns?market=kr&tf=1d", false, 200)
	for _, symbol := range zoneBinanceSymbols {
		for _, tf := range []string{"1h", "1d"} {
			if n := feed.count()[symbol+" "+tf]; n != 1 {
				t.Errorf("%s %s reads = %d", symbol, tf, n)
			}
		}
	}
}

func TestPatternsPostFormationEvidence(t *testing.T) {
	end := zoneStart.Add(2 * time.Hour)
	b := jBar{T: end.Add(-time.Hour).Unix(), end: end, follows: true,
		S: "ok", O: "100", H: "101", L: "99", C: "100"}
	for _, tc := range []struct {
		name    string
		bar     jBar
		now     time.Time
		dropped int
	}{
		{"complete", b, end, 0},
		{"elapsed missing hour", b, end.Add(time.Hour), 1},
		{"missing prior slot", func() jBar { bar := b; bar.follows = false; return bar }(), end, 1},
		{"unknown bar", func() jBar { bar := b; bar.S = "unknown"; return bar }(), end, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &chartData{Market: "binance", TF: "1h", StepSec: 3600, Bars: []jBar{tc.bar},
				Patterns: []jPattern{{FormedT: zoneStart.Unix(), neckline: big.NewRat(100, 1)}}}
			from := newestClose(&chartData{Bars: []jBar{b}})
			rows, dropped := openPatterns(d, patternCandidate{}, from, tc.now)
			if dropped != tc.dropped || len(rows) != 1-tc.dropped {
				t.Errorf("got %d rows and %d dropped", len(rows), dropped)
			}
		})
	}
}

type batchPatternFixture struct {
	fakePatternUniverse
	batches   map[string][][]string
	now       time.Time
	failFirst bool
	mu        sync.Mutex
}

func (f *batchPatternFixture) ReadPatternDaily(ctx context.Context, q chartseries.Request, keys []string) (map[string][]chartseries.Bar, error) {
	f.mu.Lock()
	f.batches[q.Market] = append(f.batches[q.Market], slices.Clone(keys))
	fail := f.failFirst && len(f.batches[q.Market]) == 1
	f.mu.Unlock()
	if fail {
		return nil, context.DeadlineExceeded
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(25 * time.Millisecond):
	}
	venue := "KRX"
	if q.Market == "us" {
		venue = "NASD"
	}
	bar := chartseries.Bar{
		Row: chartseries.Row{At: f.now.Add(-48 * time.Hour), Open: "100", High: "101", Low: "99", Close: "100", Venue: venue},
		End: f.now.Add(-24 * time.Hour), Complete: true,
	}
	bars := make(map[string][]chartseries.Bar, len(keys))
	for _, key := range keys {
		bars[key] = []chartseries.Bar{bar}
	}
	return bars, nil
}

type patternInteractiveReader struct {
	calls atomic.Int32
	bars  []chartseries.Bar
}

func (f *patternInteractiveReader) ReadChart(ctx context.Context, _ chartseries.Request) (chartseries.Result, error) {
	f.calls.Add(1)
	if f.bars == nil {
		select {
		case <-ctx.Done():
			return chartseries.Result{}, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return chartseries.Result{Source: chartseries.Database, Bars: f.bars}, nil
}

type patternUsageStore struct {
	mu   sync.Mutex
	hits []collectionusage.Hit
}

func (s *patternUsageStore) Record(_ context.Context, h collectionusage.Hit) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hits = append(s.hits, h)
	return nil
}

func (*patternUsageStore) Snapshot(context.Context) ([]collectionusage.Hit, error) { return nil, nil }

func TestPatternsBatchReadsBothMarketCaps(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	zoneClock(t, now)
	budget := patternScanBudget
	patternScanBudget = time.Second
	t.Cleanup(func() { patternScanBudget = budget })
	f := &batchPatternFixture{fakePatternUniverse: fakePatternUniverse{}, now: now, batches: map[string][][]string{}}
	for _, market := range []string{"kr", "us"} {
		for i := 0; i < 605; i++ {
			f.fakePatternUniverse[market] = append(f.fakePatternUniverse[market], PatternUniverseRow{
				Symbol: fmt.Sprintf("S%03d", i), AverageValue: fmt.Sprint(3000000000 + i), Bars: 20,
			})
		}
	}
	interactive := &patternInteractiveReader{}
	h, err := New(&fixture{}, WithChart(interactive), WithPatternUniverse(f))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/patterns?tf=1d", false, 200)
	if failures := section(t, body, "읽지 못한 종목"); failures != "" {
		t.Fatal("complete stored batches produced unreadable rows")
	}
	for _, market := range []string{"kr", "us"} {
		batches := f.batches[market]
		cap := map[string]int{"kr": 600, "us": 300}[market]
		if len(batches) != 1 || len(batches[0]) != cap || batches[0][0] != "S604" ||
			batches[0][cap-1] != fmt.Sprintf("S%03d", 605-cap) {
			t.Errorf("%s did not read the top %d symbols in one batch", market, cap)
		}
	}
	if n := interactive.calls.Load(); n != 0 {
		t.Errorf("interactive chart calls = %d", n)
	}
}

func TestPatternsMakesNoPersistentUsageWrites(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	zoneClock(t, now)
	f := &batchPatternFixture{
		fakePatternUniverse: fakePatternUniverse{"kr": {{Symbol: "005930", AverageValue: "3000000000", Bars: 20}}},
		now:                 now, batches: map[string][][]string{},
	}
	interactive := &patternInteractiveReader{bars: []chartseries.Bar{{
		Row: chartseries.Row{At: now.Add(-48 * time.Hour), Open: "100", High: "101", Low: "99", Close: "100", Venue: "KRX"},
		End: now.Add(-24 * time.Hour), Complete: true,
	}}}
	store := &patternUsageStore{}
	h, err := New(&fixture{}, WithChart(interactive), WithPatternUniverse(f),
		WithCollectionStatus(nil, collectionusage.NewWithStore(store)))
	if err != nil {
		t.Fatal(err)
	}
	request(t, h, "GET", "/patterns?market=kr", false, 200)
	request(t, h, "GET", "/patterns?market=kr", false, 200)
	request(t, h, "GET", "/patterns?market=bad", false, 404)
	if len(store.hits) != 0 {
		t.Errorf("persistent usage writes: %+v", store.hits)
	}
	if interactive.calls.Load() != 0 {
		t.Error("pattern scan called interactive chart reader")
	}
}

func TestPatternsRetriesFailedBatch(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	zoneClock(t, now)
	f := &batchPatternFixture{
		fakePatternUniverse: fakePatternUniverse{"kr": {{Symbol: "005930", AverageValue: "3000000000", Bars: 20}}},
		now:                 now, batches: map[string][][]string{}, failFirst: true,
	}
	h, err := New(&fixture{}, WithPatternUniverse(f))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/patterns?market=kr", false, 200)
	if !lineWith(failureRows(t, body), "005930", "저장 일봉을 읽지 못했습니다") {
		t.Error("first batch error did not produce a reason row")
	}
	for range 2 {
		body = request(t, h, "GET", "/patterns?market=kr", false, 200)
		if section(t, body, "읽지 못한 종목") != "" {
			t.Error("successful retry showed stale failures")
		}
	}
	if n := len(f.batches["kr"]); n != 2 {
		t.Errorf("batch reads = %d, want two attempts", n)
	}
}

func TestPatternsOpenDailyBarCannotSupplyLastClose(t *testing.T) {
	now := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	bar := chartseries.Bar{Row: chartseries.Row{
		At: now.Add(-18 * time.Hour), Open: "100", High: "101", Low: "99", Close: "100", Venue: "KRX",
	}, End: now.Add(2 * time.Hour), Complete: true}
	srv := server{chart: &patternInteractiveReader{bars: []chartseries.Bar{bar}}}
	_, reason := srv.symbolPatterns(context.Background(), patternGroup{"kr", "1d"}, scanSymbol{Symbol: "005930"}, now)
	if reason != "마감된 봉의 종가가 없습니다" {
		t.Errorf("a priced open daily bar supplied the last closed close (reason %q)", reason)
	}
}

func TestPatternsDoubleNeedsBarsBetweenExtremes(t *testing.T) {
	bars := make([]jBar, 0, 4)
	for _, hour := range []int{0, 2, 3, 4} {
		at := zoneStart.Add(time.Duration(hour) * time.Hour)
		bars = append(bars, jBar{T: at.Unix(), end: at.Add(time.Hour), follows: hour > 2,
			S: "ok", O: "100", H: "101", L: "99", C: "100"})
	}
	for _, kind := range []string{chartseries.PatternDoubleTop, chartseries.PatternDoubleBottom} {
		d := &chartData{Market: "binance", TF: "1h", StepSec: 3600, Bars: bars,
			Patterns: []jPattern{{Kind: kind, FirstT: zoneStart.Unix(), FormedT: bars[2].end.Unix(), neckline: big.NewRat(100, 1)}}}
		rows, dropped := openPatterns(d, patternCandidate{}, newestClose(d), bars[3].end)
		if len(rows) != 0 || dropped != 1 {
			t.Errorf("%s with a gap between the extremes: got %d rows, %d dropped", kind, len(rows), dropped)
		}
	}
}

func TestNewestPatternCloseChoosesPreviousClosedDailyBar(t *testing.T) {
	now := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	d := &chartData{Bars: []jBar{
		{T: now.Add(-42 * time.Hour).Unix(), end: now.Add(-22 * time.Hour),
			S: "ok", O: "100", H: "103", L: "99", C: "100"},
		{T: now.Add(-18 * time.Hour).Unix(), end: now.Add(2 * time.Hour),
			S: "ok", O: "100", H: "103", L: "99", C: "102"},
	}}
	if last := newestPatternClose(d, now); last == nil || last.text != "100" {
		t.Fatalf("last closed price = %+v, want previous bar's 100", last)
	}
}

type edgePatternReader struct {
	fakePatternUniverse
	testChartSource
}

func (r edgePatternReader) ReadPatternDaily(ctx context.Context, q chartseries.Request, symbols []string) (map[string][]chartseries.Bar, error) {
	q.Symbol = symbols[0]
	result, err := r.ReadChart(ctx, q)
	return map[string][]chartseries.Bar{q.Symbol: result.Bars}, err
}

func TestPatternsFirstDailyPivotMatchesChart(t *testing.T) {
	now := time.Date(2026, 12, 19, 8, 0, 0, 0, kst)
	zoneClock(t, now)
	for market, venue := range map[string]string{"kr": "KRX", "us": "NASD"} {
		t.Run(market, func(t *testing.T) {
			from, _ := chartDateWindow(now, 180)
			_, fixture, _ := patternFixtures(t)
			// Place the first high on the first displayed session. Its left
			// neighbours are available only in the chart's detection margin.
			var rows []chartseries.Row
			first := 0
			for end := chartseries.DailyEndAfter(market, from.AddDate(0, 0, -14)); !end.IsZero() && end.Before(now); end = chartseries.DailyEndAfter(market, end) {
				at := end.UTC().Truncate(24 * time.Hour)
				if market == "us" {
					at = at.Add(12 * time.Hour)
				}
				if at.Before(from) {
					first++
				}
				rows = append(rows, chartseries.Row{At: at, Venue: venue, Open: "94", High: "96", Low: "92", Close: "94", Volume: "1"})
			}
			for i, bar := range fixture {
				row := &rows[first-2+i]
				row.High, row.Low, row.Open, row.Close = bar.High, bar.Low, bar.Close, bar.Close
			}
			reader := edgePatternReader{
				fakePatternUniverse{market: {{Symbol: "ABC", AverageValue: "3000000000", Bars: 20}}},
				func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
					return chartseries.Result{Source: chartseries.Database, Bars: chartseries.Daily(q, rows)}, nil
				},
			}
			s := server{chart: reader, patternUniverse: reader, patterns: newPatternState()}
			group := patternGroup{Market: market, TF: "1d"}
			ctx := context.Background()
			want, reason := s.symbolPatterns(ctx, group, scanSymbol{Symbol: "ABC"}, now)
			if len(want) == 0 || want[0].Pattern.FirstT != rows[first].At.Unix() {
				t.Fatalf("missing first-session chart candidate: %s (%d candidates)", reason, len(want))
			}
			got, err := s.readPatterns(ctx, group)
			if err != nil || !reflect.DeepEqual(got.Patterns, want) {
				t.Fatalf("list has %d candidates, chart has %d, failures %v, err %v", len(got.Patterns), len(want), got.Failures, err)
			}
		})
	}
}
