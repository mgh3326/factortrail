package board

import (
	"context"
	"html"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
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
