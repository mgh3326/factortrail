package predictionscore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// fakeChartAPI answers 1m (or 1d) statuses from a map, the way the chart API
// answers a range: only the bars it has are in the response.
type fakeChartAPI struct {
	statuses map[time.Time]chartapi.BarStatus
	queries  []chartapi.Query
	err      error
}

func (f *fakeChartAPI) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	f.queries = append(f.queries, q)
	if f.err != nil {
		return chartapi.Response{}, f.err
	}
	step := time.Minute
	if q.Interval == chartapi.Interval1d {
		step = 24 * time.Hour
	}
	var out []chartapi.BarStatus
	for t := q.From; t.Before(q.To); t = t.Add(step) {
		if bs, ok := f.statuses[t]; ok {
			out = append(out, bs)
		}
	}
	return chartapi.Response{Bars: out}, nil
}

// noExchange fails the test when an exchange reader is called: with the chart
// API configured, no request may go to AT or to Binance.
type noExchange struct{ t *testing.T }

func (n noExchange) GetBars(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error) {
	n.t.Fatal("AT was read while the chart API is configured")
	return nil, nil
}

func (n noExchange) ClosedUntil(context.Context, string, string, time.Time, int) ([]binancepublic.Kline, error) {
	n.t.Fatal("Binance klines were read while the chart API is configured")
	return nil, nil
}

var chartBase = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

func chartMinutes(from time.Time, n int, mutate func(i int, t time.Time) (chartapi.BarStatus, bool)) map[time.Time]chartapi.BarStatus {
	m := map[time.Time]chartapi.BarStatus{}
	for i := 0; i < n; i++ {
		t := from.Add(time.Duration(i) * time.Minute)
		if bs, ok := mutate(i, t); ok {
			m[t] = bs
			continue
		}
		m[t] = chartapi.BarStatus{Time: t, Status: chartapi.StatusConfirmed, Bar: &chartapi.Bar{Open: "100", High: "100", Low: "100", Close: "100", Volume: "1"}}
	}
	return m
}

func targetRow(symbol, tf string, target time.Time, kind, level string) predictions.Row {
	return predictions.Row{
		ID: 1, CreatedAt: target.Add(-time.Hour), Mode: "live", Author: "claude", Symbol: symbol, TF: tf,
		TargetBarOpenAt: target, Kind: kind, Level: level, Probability: "0.6",
	}
}

func TestChartTargetBarFoldsMinutesAndNeverReadsAT(t *testing.T) {
	chart := &fakeChartAPI{statuses: chartMinutes(chartBase, 60, func(i int, _ time.Time) (chartapi.BarStatus, bool) {
		if i == 30 {
			return chartapi.BarStatus{Time: chartBase.Add(30 * time.Minute), Status: chartapi.StatusConfirmed,
				Bar: &chartapi.Bar{Open: "100", High: "107", Low: "95", Close: "101", Volume: "2"}}, true
		}
		return chartapi.BarStatus{}, false
	})}
	reader := Reader{AT: noExchange{t}, Klines: noExchange{t}, Chart: chart}
	sym := Symbol{Exchange: "UPBIT", Ticker: "BTCKRW", ATSymbol: "KRW-BTC"}

	got := reader.TargetBars(context.Background(), sym, "1h", []time.Time{chartBase})[chartBase]
	if got.Err != nil {
		t.Fatalf("err = %v", got.Err)
	}
	if got.Bar.High != "107" || got.Bar.Low != "95" || got.Bar.Close != "100" || !got.Bar.CloseAt.Equal(chartBase.Add(time.Hour)) {
		t.Fatalf("bar = %+v, want high 107 low 95 close 100 (the last minute) closing at 1h", got.Bar)
	}
	if len(chart.queries) != 1 || chart.queries[0].Venue != "upbit" || chart.queries[0].Symbol != "KRW-BTC" || chart.queries[0].Interval != chartapi.Interval1m {
		t.Fatalf("queries = %+v, want one upbit KRW-BTC 1m request", chart.queries)
	}
}

func TestChartNotCollectedMinuteScoresUnknownNeverMiss(t *testing.T) {
	chart := &fakeChartAPI{statuses: chartMinutes(chartBase, 60, func(i int, t time.Time) (chartapi.BarStatus, bool) {
		if i == 10 {
			return chartapi.BarStatus{Time: t, Status: chartapi.StatusNotCollected}, true
		}
		return chartapi.BarStatus{}, false
	})}
	reader := Reader{AT: noExchange{t}, Klines: noExchange{t}, Chart: chart}
	now := chartBase.Add(3 * time.Hour)
	rows := []predictions.Row{targetRow("UPBIT:BTCKRW", "1h", chartBase, "close_above", "50")}

	rep := Score(context.Background(), reader, rows, now)
	if rep.Rows[0].Result != Unknown || rep.Rows[0].Reason != ReasonCoverageUnknown {
		t.Fatalf("result = %s/%s, want unknown/coverage_unknown", rep.Rows[0].Result, rep.Rows[0].Reason)
	}
}

func TestChartNoTradeBarIsNotAHitOrMiss(t *testing.T) {
	chart := &fakeChartAPI{statuses: chartMinutes(chartBase, 60, func(_ int, t time.Time) (chartapi.BarStatus, bool) {
		return chartapi.BarStatus{Time: t, Status: chartapi.StatusNoTrade}, true
	})}
	reader := Reader{AT: noExchange{t}, Klines: noExchange{t}, Chart: chart}
	rows := []predictions.Row{targetRow("UPBIT:BTCKRW", "1h", chartBase, "close_above", "50")}

	rep := Score(context.Background(), reader, rows, chartBase.Add(3*time.Hour))
	if rep.Rows[0].Result != Unknown || rep.Rows[0].Reason != ReasonBarMissing {
		t.Fatalf("result = %s/%s, want unknown/bar_missing for a bar with no trades", rep.Rows[0].Result, rep.Rows[0].Reason)
	}
}

func TestChartHitUsesTheFoldedBar(t *testing.T) {
	chart := &fakeChartAPI{statuses: chartMinutes(chartBase, 60, func(i int, t time.Time) (chartapi.BarStatus, bool) {
		if i == 59 {
			return chartapi.BarStatus{Time: t, Status: chartapi.StatusConfirmed,
				Bar: &chartapi.Bar{Open: "100", High: "100", Low: "100", Close: "102", Volume: "1"}}, true
		}
		return chartapi.BarStatus{}, false
	})}
	reader := Reader{AT: noExchange{t}, Klines: noExchange{t}, Chart: chart}
	rows := []predictions.Row{targetRow("UPBIT:BTCKRW", "1h", chartBase, "close_above", "101")}

	rep := Score(context.Background(), reader, rows, chartBase.Add(3*time.Hour))
	if rep.Rows[0].Result != Hit || rep.Rows[0].TargetBar == nil || rep.Rows[0].TargetBar.Close != "102" {
		t.Fatalf("row = %+v, want a hit on close 102", rep.Rows[0])
	}
}

func TestChartUnroutedSymbolAndFailedReadAreNotMisses(t *testing.T) {
	chart := &fakeChartAPI{}
	reader := Reader{AT: noExchange{t}, Klines: noExchange{t}, Chart: chart}
	now := chartBase.Add(3 * time.Hour)

	rep := Score(context.Background(), reader, []predictions.Row{targetRow("UPBIT:BTCBTC", "1h", chartBase, "close_above", "1")}, now)
	if rep.Rows[0].Result != Unknown || rep.Rows[0].Reason != ReasonNotConfigured {
		t.Fatalf("unrouted: %s/%s, want unknown/source_not_configured", rep.Rows[0].Result, rep.Rows[0].Reason)
	}
	if len(chart.queries) != 0 {
		t.Fatalf("an unrouted symbol reached the chart API: %+v", chart.queries)
	}

	chart.err = errors.New("network down")
	rep = Score(context.Background(), reader, []predictions.Row{targetRow("BINANCE:BTCUSDT", "1h", chartBase, "close_above", "1")}, now)
	if rep.Rows[0].Result != Unknown || rep.Rows[0].Reason != ReasonSourceError {
		t.Fatalf("failed read: %s/%s, want unknown/source_unavailable", rep.Rows[0].Result, rep.Rows[0].Reason)
	}
}
