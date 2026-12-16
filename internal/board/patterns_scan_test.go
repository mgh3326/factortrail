package board

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

type scanUniverseFixture struct {
	rows                  []PatternUniverseRow
	universeErr, dailyErr error
	dailyReads            atomic.Int64
}

func (f *scanUniverseFixture) ReadPatternUniverse(context.Context, string) ([]PatternUniverseRow, error) {
	return f.rows, f.universeErr
}

func (f *scanUniverseFixture) ReadPatternDaily(context.Context, chartseries.Request, []string) (map[string][]chartseries.Bar, error) {
	f.dailyReads.Add(1)
	return map[string][]chartseries.Bar{}, f.dailyErr
}

func scanServer(t *testing.T, opts ...Option) *server {
	t.Helper()
	var srv *server
	if _, err := New(&fixture{}, append(opts, func(s *server) { srv = s })...); err != nil {
		t.Fatal(err)
	}
	return srv
}

// Each way a scan can have no universe or an unread symbol keeps its own reason
// and count. The pattern and false-breakout scans share these.
func TestPatternScanReasons(t *testing.T) {
	zoneClock(t, zoneStart.Add(14*time.Hour+30*time.Minute))
	listed := []PatternUniverseRow{{Symbol: "005930", AverageValue: "3000000000", Bars: 20}}
	below := []PatternUniverseRow{{Symbol: "000001", AverageValue: "1", Bars: 20}}
	listErr, dailyErr := errors.New("list"), errors.New("daily")
	kr := patternGroup{Market: "kr", TF: "1d"}
	for _, tc := range []struct {
		name       string
		universe   *scanUniverseFixture
		group      patternGroup
		note       string
		symbols    int
		unread     string
		err        error
		dailyReads int64
	}{
		{name: "binance reader not set", group: patternGroup{Market: "binance", TF: "1h"}, note: "바이낸스 봉 읽기가 설정되지 않았습니다"},
		{name: "universe reader not set", group: kr, note: "저장 봉 종목 읽기가 설정되지 않았습니다"},
		{name: "universe read fails", universe: &scanUniverseFixture{universeErr: listErr}, group: kr,
			note: "종목 목록을 읽지 못했습니다", err: listErr},
		{name: "no symbol qualifies", universe: &scanUniverseFixture{rows: below}, group: kr},
		{name: "daily read fails", universe: &scanUniverseFixture{rows: listed, dailyErr: dailyErr}, group: kr,
			note: "저장 일봉을 읽지 못했습니다", symbols: 1, unread: "저장 일봉을 읽지 못했습니다", err: dailyErr, dailyReads: 1},
		{name: "symbol without stored bars", universe: &scanUniverseFixture{rows: listed}, group: kr,
			symbols: 1, unread: "미수집/불명 · 이 구간의 저장 봉이 없습니다", dailyReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var opts []Option
			if tc.universe != nil {
				opts = append(opts, WithPatternUniverse(tc.universe))
			}
			scan, err := scanServer(t, opts...).readPatterns(context.Background(), tc.group)
			if !errors.Is(err, tc.err) || scan.Note != tc.note || scan.Symbols != tc.symbols {
				t.Fatalf("note %q, symbols %d, err %v", scan.Note, scan.Symbols, err)
			}
			var want []scanFailure
			if tc.unread != "" {
				want = []scanFailure{{"kr", "005930", "1d", tc.unread}}
			}
			if !slices.Equal(scan.Failures, want) {
				t.Errorf("failures %+v", scan.Failures)
			}
			if tc.universe != nil && tc.universe.dailyReads.Load() != tc.dailyReads {
				t.Errorf("daily reads %d", tc.universe.dailyReads.Load())
			}
		})
	}
}

// A symbol whose bars did not arrive says why: the time budget first, then the
// reader's error.
func TestPatternScanUnreadSymbolReason(t *testing.T) {
	_, srv, feed, _ := binanceZones(t)
	group, symbol := patternGroup{Market: "binance", TF: "1h"}, scanSymbol{Symbol: "BTCUSDT"}
	feed.fail["BTCUSDT"] = true
	if _, reason := srv.symbolPatterns(context.Background(), group, symbol, nowFunc()); reason != "바이낸스 현물 봉을 불러오지 못했습니다" {
		t.Errorf("reader error: %q", reason)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, reason := srv.symbolPatterns(cancelled, group, symbol, nowFunc()); reason != "시간 초과로 읽지 못했습니다" {
		t.Errorf("out of time: %q", reason)
	}
}

// A universe without a daily reader never falls back to the interactive chart
// reader.
func TestPatternScanDoesNotReadInteractively(t *testing.T) {
	zoneClock(t, zoneStart.Add(14*time.Hour+30*time.Minute))
	interactive := &patternInteractiveReader{}
	universe := fakePatternUniverse{"kr": {{Symbol: "005930", AverageValue: "3000000000", Bars: 20}}}
	srv := scanServer(t, WithChart(interactive), WithPatternUniverse(universe))
	scan, err := srv.readPatterns(context.Background(), patternGroup{Market: "kr", TF: "1d"})
	want := []scanFailure{{"kr", "005930", "1d", "미수집/불명 · 이 구간의 저장 봉이 없습니다"}}
	if err != nil || !slices.Equal(scan.Failures, want) || interactive.calls.Load() != 0 {
		t.Errorf("failures %+v, err %v, interactive reads %d", scan.Failures, err, interactive.calls.Load())
	}
}
