package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

type structureChartSource struct {
	incomplete time.Time
}

func (s structureChartSource) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	out := chartapi.Response{}
	if q.Interval == chartapi.Interval1d {
		for t := q.From; t.Before(q.To); t = t.Add(24 * time.Hour) {
			out.Bars = append(out.Bars, chartapi.BarStatus{
				Time: t, Status: chartapi.StatusConfirmed,
				Bar: &chartapi.Bar{Open: "10", High: "11", Low: "9", Close: "10", Volume: "1"},
			})
		}
		return out, nil
	}
	for t := q.From; t.Before(q.To); t = t.Add(time.Minute) {
		st := chartapi.StatusConfirmed
		var bar *chartapi.Bar
		if t.Equal(s.incomplete) {
			st = chartapi.StatusNotCollected
		} else {
			bar = &chartapi.Bar{Open: "10", High: "11", Low: "9", Close: "10", Volume: "1"}
		}
		out.Bars = append(out.Bars, chartapi.BarStatus{Time: t, Status: st, Bar: bar})
	}
	return out, nil
}

func TestChartStructureUntilRefusesIncompleteChartCoverage(t *testing.T) {
	nowFunc = func() time.Time { return time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC) }
	tCleanupCharts := func() { nowFunc = time.Now }
	t.Cleanup(tCleanupCharts)
	cutoff := time.Date(2026, 3, 20, 0, 0, 0, 0, time.UTC)
	src := structureChartSource{incomplete: cutoff.Add(-10 * time.Hour).Truncate(time.Hour)}
	s := predServer(t, Options{Predictions: &memStore{}, Chart: src})
	tr := s.call(t, "chart_structure_until", map[string]any{
		"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339),
	})
	if !tr.IsError || !strings.HasPrefix(tr.text(), codeIncompleteHistory+" · ") {
		t.Fatalf("result isError=%v text=%q, want %s", tr.IsError, tr.text(), codeIncompleteHistory)
	}
}

func TestChartStructureUntilRefusesPartialATBar(t *testing.T) {
	nowFunc = func() time.Time { return structStart.Add(24 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	start := structStart
	cutoff := start.Add(2 * time.Hour)
	retro := &fakeRetro{}
	retro.get = func(q *autotrader.GetBarsParams) autotrader.Result {
		if string(q.Tf) == "1d" {
			return page(upbitRow(start, "5", false))
		}
		full := upbitRow(start.Add(time.Hour), "151", false)
		partial := upbitRow(start, "150", false)
		partial["coverage_reason"] = "collection_unproven"
		return page(partial, full)
	}
	s := predServer(t, Options{Predictions: &memStore{}, Retro: retro})
	tr := s.call(t, "chart_structure_until", map[string]any{
		"symbol": "UPBIT:BTCKRW", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339),
	})
	if !tr.IsError || !strings.HasPrefix(tr.text(), codeIncompleteHistory+" · ") {
		t.Fatalf("result isError=%v text=%q, want %s", tr.IsError, tr.text(), codeIncompleteHistory)
	}
}

func nativeWeeklyTool(t *testing.T, dailyRows, weeklyRows [][4]string, dailyStart, weeklyStart time.Time, cutoff time.Time, ignore bool) structureUntilOut {
	t.Helper()
	fake := &structureKlines{ignoreCutoff: ignore, rows: map[string][]binancepublic.Kline{
		"1d": klinesOf(dailyStart, 24*time.Hour, dailyRows...),
		"1w": klinesOf(weeklyStart, structureWeek, weeklyRows...),
	}}
	s := predServer(t, Options{Predictions: &memStore{}, Klines: fake})
	tr := s.call(t, "chart_structure_until", map[string]any{
		"symbol": "BINANCE:BTCUSDT", "tf": "1d", "cutoff": cutoff.Format(time.RFC3339),
	})
	if tr.IsError {
		t.Fatalf("tool error: %s", tr.text())
	}
	var out structureUntilOut
	if err := json.Unmarshal(tr.StructuredContent, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestChartStructureUntilReadsNativeWeeklyCoverage(t *testing.T) {
	nowFunc = func() time.Time { return time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = time.Now })

	t.Run("listing week with daily bars starting Thursday", func(t *testing.T) {
		weekStart := time.Date(2017, 8, 14, 0, 0, 0, 0, time.UTC)
		cutoff := weekStart.Add(structureWeek)
		daily := klinesOf(weekStart.Add(3*24*time.Hour), 24*time.Hour,
			barRow("1", "2", "1", "1"), barRow("1", "2", "1", "1"),
			barRow("1", "2", "1", "1"), barRow("1", "2", "1", "1"))
		weekly := klinesOf(weekStart, structureWeek, barRow("1", "2", "1", "1"))
		fake := &structureKlines{rows: map[string][]binancepublic.Kline{"1d": daily, "1w": weekly}}
		s := predServer(t, Options{Predictions: &memStore{}, Klines: fake})
		tr := s.call(t, "chart_structure_until", map[string]any{
			"symbol": "BINANCE:BTCUSDT", "tf": "1d", "cutoff": cutoff.Format(time.RFC3339),
		})
		if tr.IsError {
			t.Fatalf("tool error: %s", tr.text())
		}
		var out structureUntilOut
		if err := json.Unmarshal(tr.StructuredContent, &out); err != nil {
			t.Fatal(err)
		}
		if out.HTFTrend.Weekly.CloseAt == nil || !out.HTFTrend.Weekly.CloseAt.Equal(cutoff) {
			t.Errorf("weekly trend = %+v, want close_at %v", out.HTFTrend.Weekly, cutoff)
		}
	})

	t.Run("missing daily day in newest closed week", func(t *testing.T) {
		cutoff := structStart.Add(14 * 24 * time.Hour)
		rows := [][4]string{}
		for range 13 {
			rows = append(rows, barRow("1", "2", "1", "1"))
		}
		weeklyRows := [][4]string{barRow("1", "2", "1", "1"), barRow("1", "2", "1", "1")}
		fake := &structureKlines{rows: map[string][]binancepublic.Kline{
			"1d": klinesOf(structStart, 24*time.Hour, rows...),
			"1w": klinesOf(structStart, structureWeek, weeklyRows...),
		}}
		s := predServer(t, Options{Predictions: &memStore{}, Klines: fake})
		tr := s.call(t, "chart_structure_until", map[string]any{
			"symbol": "BINANCE:BTCUSDT", "tf": "1d", "cutoff": cutoff.Format(time.RFC3339),
		})
		if tr.IsError {
			t.Fatalf("tool error: %s", tr.text())
		}
		var out structureUntilOut
		if err := json.Unmarshal(tr.StructuredContent, &out); err != nil {
			t.Fatal(err)
		}
		if out.HTFTrend.Weekly.CloseAt == nil || !out.HTFTrend.Weekly.CloseAt.Equal(cutoff) {
			t.Errorf("weekly trend = %+v, want close_at %v", out.HTFTrend.Weekly, cutoff)
		}
	})
}

func TestChartStructureUntilNeverLooksAheadWeekly(t *testing.T) {
	nowFunc = func() time.Time { return time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = time.Now })

	weeklyRows := [][4]string{
		barRow("1.5", "2", "1.5", "2"),
		barRow("2", "3", "2", "3"),
		barRow("1", "10", "1", "10"),
		barRow("2.2", "3", "2.2", "3"),
		barRow("2.05", "2.5", "2.05", "2.5"),
		barRow("2", "20", "2", "20"),
		barRow("3", "4", "3", "4"),
		barRow("2.5", "3", "2.5", "3"),
	}
	weeklyClose := structStart.Add(8 * structureWeek)
	cutoff := weeklyClose.Add(-time.Second)
	dayStart := structStart.Add(7 * structureWeek)
	dailyBase := [][4]string{}
	for range 6 {
		dailyBase = append(dailyBase, barRow("1", "2", "1", "1"))
	}
	dailyFuture := append(append([][4]string{}, dailyBase...), barRow("1", "2", "1", "1"))

	base := nativeWeeklyTool(t, dailyBase, weeklyRows[:7], dayStart, structStart, cutoff, true)
	future := nativeWeeklyTool(t, dailyFuture, weeklyRows, dayStart, structStart, cutoff, true)
	baseJSON, _ := json.Marshal(base)
	futureJSON, _ := json.Marshal(future)
	if string(baseJSON) != string(futureJSON) {
		t.Fatalf("future bars changed output:\n%s\n%s", baseJSON, futureJSON)
	}
	wantClose := structStart.Add(7 * structureWeek)
	if base.HTFTrend.Weekly.CloseAt == nil || !base.HTFTrend.Weekly.CloseAt.Equal(wantClose) {
		t.Fatalf("weekly close_at = %v, want %v", base.HTFTrend.Weekly.CloseAt, wantClose)
	}
	if base.HTFTrend.Weekly.Trend != "range" {
		t.Errorf("weekly trend = %q, want range at cutoff", base.HTFTrend.Weekly.Trend)
	}
	closedBars := mustStructureBars(t, structStart, structureWeek, weeklyRows[:7]...)
	allBars := mustStructureBars(t, structStart, structureWeek, weeklyRows...)
	if htfTrendLabel(testWeekly, closedBars, 2) == htfTrendLabel(testWeekly, allBars, 2) || htfTrendLabel(testWeekly, allBars, 2) != "up" {
		t.Fatalf("counterfactual weekly trend = %q -> %q, want range -> up", htfTrendLabel(testWeekly, closedBars, 2), htfTrendLabel(testWeekly, allBars, 2))
	}
}
