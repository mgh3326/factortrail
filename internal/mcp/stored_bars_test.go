package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
)

type storedChartFunc func(context.Context, chartseries.Request) (chartseries.Result, error)

func (f storedChartFunc) ReadChart(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
	return f(ctx, q)
}

func TestChartUntilStoredStockUnavailable(t *testing.T) {
	stored := storedChartFunc(func(context.Context, chartseries.Request) (chartseries.Result, error) {
		return chartseries.Result{Reasons: []string{"stored_unavailable"}}, nil
	})
	s := predServer(t, Options{Predictions: &memStore{}, StoredChart: stored})
	got := s.call(t, "chart_bars_until", map[string]any{"symbol": "KRX:005930", "tf": "1d", "cutoff": "2026-11-09T09:00:00Z"})
	if !got.IsError || !strings.Contains(got.text(), codeUpstream) || !strings.Contains(got.text(), "stored stock bars could not be read") {
		t.Fatalf("unavailable stock: %s", got.text())
	}
}

func TestChartUntilStoredStockBars(t *testing.T) {
	for _, tc := range []struct {
		symbol, market, ticker, venue, segment string
		open                                   time.Time
	}{
		{"KRX:005930", "kr", "005930", "KRX", "KRX_REGULAR", time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)},
		{"NASDAQ:AAPL", "us", "AAPL", "NASD", "US_REGULAR", time.Date(2026, 11, 9, 14, 30, 0, 0, time.UTC)},
		{"NYSE:BRK.B", "us", "BRK.B", "NYSE", "US_REGULAR", time.Date(2026, 11, 9, 14, 30, 0, 0, time.UTC)},
		{"AMEX:SPY", "us", "SPY", "AMEX", "US_REGULAR", time.Date(2026, 11, 9, 14, 30, 0, 0, time.UTC)},
	} {
		t.Run(tc.symbol, func(t *testing.T) {
			firstOpen := tc.open.Add(4 * time.Hour)
			firstClose := tc.open.Add(6*time.Hour + 30*time.Minute)
			secondOpen := tc.open.Add(24 * time.Hour)
			cutoff := secondOpen.Add(4 * time.Hour)
			stored := storedChartFunc(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
				if !q.AsOf.Equal(cutoff) || q.Until.After(cutoff) {
					t.Fatalf("read exceeded cutoff: %+v", q)
				}
				if q.Symbol == "UNKNOWN" {
					return chartseries.Result{}, nil
				}
				if q.Market != tc.market || q.Symbol != tc.ticker {
					t.Fatalf("read routed to %+v", q)
				}
				var rows []chartseries.Row
				add := func(at time.Time, venue string) {
					rows = append(rows, chartseries.Row{At: at, Venue: venue, Segment: tc.segment,
						Open: "1.25", High: "2", Low: "1", Close: "1.5", Volume: "1"})
				}
				switch q.TF {
				case "4h":
					for at := firstOpen; at.Before(firstClose); at = at.Add(time.Minute) {
						add(at, tc.venue)
						add(at, "OTHER")
					}
					for at := secondOpen; at.Before(cutoff); at = at.Add(time.Minute) {
						add(at, tc.venue)
					}
					bars, _ := chartseries.Aggregate(q, rows, 4*time.Hour, nil, time.Time{})
					return chartseries.Result{Bars: bars}, nil
				case "1d":
					add(time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC), tc.venue)
					rows[0].Segment = ""
					return chartseries.Result{Bars: chartseries.Daily(q, rows)}, nil
				default:
					t.Fatalf("unexpected timeframe %s", q.TF)
					return chartseries.Result{}, nil
				}
			})
			s := predServer(t, Options{Predictions: &memStore{}, StoredChart: stored})
			args := map[string]any{"symbol": tc.symbol, "tf": "4h", "cutoff": cutoff.Format(time.RFC3339), "count": 2}
			bars := decodeContent[barsUntilOut](t, s.call(t, "chart_bars_until", args))
			if bars.SealedWindow || bars.Source != "stored" || len(bars.Bars) != 2 || !bars.Bars[0].OpenAt.Equal(firstOpen) ||
				!bars.Bars[0].CloseAt.Equal(firstClose) || !bars.Bars[1].OpenAt.Equal(secondOpen) || !bars.Bars[1].CloseAt.Equal(cutoff) ||
				bars.Bars[0].Open != "1.25" || bars.Bars[0].Volume != "150" {
				t.Fatalf("unexpected stock bars: %+v", bars)
			}
			for _, b := range bars.Bars {
				assertPracticeKST(t, b.OpenAtKST, b.OpenAt)
				assertPracticeKST(t, b.CloseAtKST, b.CloseAt)
			}
			delete(args, "count")
			structure := decodeContent[structureUntilOut](t, s.call(t, "chart_structure_until", args))
			if structure.SealedWindow || structure.Meta.BarsUsed != 2 || structure.HTFTrend.Daily.CloseAt == nil ||
				structure.HTFTrend.Daily.CloseAt.After(cutoff) {
				t.Fatalf("unexpected stock structure: %+v", structure)
			}
			assertPracticeKST(t, structure.Meta.LastBarTimeKST, secondOpen)
			args["symbol"] = "NYSE:UNKNOWN"
			for _, tool := range []string{"chart_bars_until", "chart_structure_until"} {
				got := s.call(t, tool, args)
				if !got.IsError || !strings.Contains(got.text(), "no stored closed bars for NYSE:UNKNOWN") {
					t.Errorf("%s unknown stock: %s", tool, got.text())
				}
			}
		})
	}
}

func assertPracticeKST(t *testing.T, text string, at time.Time) {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, text)
	if err != nil || !strings.HasSuffix(text, "+09:00") || !parsed.Equal(at) {
		t.Errorf("KST %q does not represent %s: %v", text, at, err)
	}
}

func TestChartUntilSealedReturnedBarAndDescriptions(t *testing.T) {
	cutoff := sealedTo.Add(12 * time.Hour)
	nowFunc = func() time.Time { return cutoff }
	t.Cleanup(func() { nowFunc = time.Now })
	start := sealedTo.Add(-5 * time.Hour)
	klines := &structureKlines{rows: map[string][]binancepublic.Kline{
		"1h": klinesOf(start, time.Hour, mainStructureRows()...),
		"1d": klinesOf(sealedTo.Add(-24*time.Hour), 24*time.Hour, dailyTrendRows()[0]),
	}}
	s := predServer(t, Options{Predictions: &memStore{}, Klines: klines})
	args := map[string]any{"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339)}
	bars := decodeContent[barsUntilOut](t, s.call(t, "chart_bars_until", args))
	if !bars.SealedWindow || bars.SealedWindowNote != sealedDateNote || len(bars.Bars) != 6 ||
		bars.Bars[0].OpenAtKST != "2027-01-01T04:00:00+09:00" {
		t.Fatalf("sealed bars: %+v", bars)
	}
	structure := decodeContent[structureUntilOut](t, s.call(t, "chart_structure_until", args))
	if !structure.SealedWindow || structure.SealedWindowNote != sealedDateNote || len(structure.Levels.Resistance) != 1 || len(structure.Fakeouts) != 1 {
		t.Fatalf("sealed structure: %+v", structure)
	}
	level := structure.Levels.Resistance[0]
	assertPracticeKST(t, level.PivotTimeKST, level.PivotTime)
	assertPracticeKST(t, level.PivotCloseAtKST, level.PivotTime.Add(time.Hour))
	assertPracticeKST(t, level.ConfirmedAtKST, level.ConfirmedAt)
	fakeout := structure.Fakeouts[0]
	assertPracticeKST(t, fakeout.BarTimeKST, fakeout.BarTime)
	assertPracticeKST(t, fakeout.BarCloseAtKST, fakeout.BarTime.Add(time.Hour))
	assertPracticeKST(t, structure.HTFTrend.Daily.CloseAtKST, sealedTo)

	raw, _ := s.rpc(t, "tools/list", map[string]any{})
	var list struct {
		Tools []struct{ Name, Description string }
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, tool := range list.Tools {
		if tool.Name != "chart_bars_until" && tool.Name != "chart_structure_until" {
			continue
		}
		seen++
		for _, form := range []string{"UPBIT:<BASE>KRW", "BINANCE:<BASE>USDT", "KRX:<6-char code>", "NASDAQ:<symbol>", "NYSE:<symbol>", "AMEX:<symbol>", "BRK.B"} {
			if !strings.Contains(tool.Description, form) {
				t.Errorf("%s description missing %q", tool.Name, form)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("found %d chart descriptions", seen)
	}
}

func TestTopDownPlatformAndSealedZoneRoundTrip(t *testing.T) {
	nowFunc = func() time.Time { return sealedTo.Add(24 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	store := &memTopDown{}
	s := topDownServer(t, store, madeKlines{until: nowFunc()})
	args := topDownArgs(sealedTo.Add(time.Hour))
	args["platform"] = "tradingview_replay"
	recorded := decodeContent[topDownRecordOut](t, s.call(t, "chart_practice_topdown_record", args))
	if !recorded.SealedWindow || recorded.SealedWindowNote != sealedNote || recorded.Row.Platform == nil ||
		*recorded.Row.Platform != "tradingview_replay" || !recorded.Row.TriggerAt.After(sealedTo) {
		t.Fatalf("recorded %+v", recorded)
	}
	delete(args, "platform")
	decodeContent[topDownRecordOut](t, s.call(t, "chart_practice_topdown_record", args))
	list := decodeContent[topDownListOut](t, s.call(t, "chart_practice_topdown_list", map[string]any{}))
	if len(list.Rows) != 2 || list.Rows[0].Platform != nil || list.Rows[1].Platform == nil || *list.Rows[1].Platform != "tradingview_replay" {
		t.Fatalf("listed %+v", list.Rows)
	}
	args["platform"] = "unknown"
	if got := s.call(t, "chart_practice_topdown_record", args); !got.IsError || len(store.rows) != 2 {
		t.Fatalf("invalid platform: %s, %d records", got.text(), len(store.rows))
	}
}

func TestStockPracticeWeekUsesTradingSessions(t *testing.T) {
	// The US exchange closed for Thanksgiving and ended early on Friday.
	monday := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
	fridayClose := monday.Add(4*24*time.Hour + 18*time.Hour)
	var rows []chartseries.Row
	for _, day := range []int{0, 1, 2, 4} {
		rows = append(rows, chartseries.Row{At: monday.AddDate(0, 0, day), Venue: "NYSE",
			Open: "1", High: "2", Low: "1", Close: "2"})
	}
	stored := storedChartFunc(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		return chartseries.Result{Bars: chartseries.Daily(q, rows)}, nil
	})
	s := predServer(t, Options{Predictions: &memStore{}, StoredChart: stored})
	for _, at := range []time.Time{fridayClose.Add(-time.Minute), fridayClose} {
		out := decodeContent[structureUntilOut](t, s.call(t, "chart_structure_until", map[string]any{
			"symbol": "NYSE:BRK.B", "tf": "1d", "cutoff": at.Format(time.RFC3339),
		}))
		weekly := out.HTFTrend.Weekly
		if at.Before(fridayClose) {
			if out.Meta.BarsUsed != 3 || weekly.CloseAt != nil {
				t.Fatalf("in-progress week: %+v", out)
			}
		} else if out.Meta.BarsUsed != 4 || weekly.CloseAt == nil || !weekly.CloseAt.Equal(fridayClose) {
			t.Fatalf("closed holiday week: %+v", out)
		} else {
			assertPracticeKST(t, weekly.OpenAtKST, monday)
			assertPracticeKST(t, weekly.CloseAtKST, fridayClose)
		}
	}
}

func TestStockPracticeFiltersExtendedHoursAndFuture(t *testing.T) {
	open := time.Date(2026, 11, 9, 5, 30, 0, 0, time.UTC)
	cutoff := open.Add(3 * time.Hour)
	bar := func(start, end time.Time, segment string) chartseries.Bar {
		return chartseries.Bar{Row: chartseries.Row{At: start, Venue: "KRX", Segment: segment,
			Open: "1", High: "2", Low: "1", Close: "1"}, End: end, Complete: true}
	}
	stored := storedChartFunc(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		if q.TF == "1d" {
			return chartseries.Result{}, nil
		}
		return chartseries.Result{Bars: []chartseries.Bar{
			bar(open, open.Add(time.Hour), "KRX_REGULAR"),
			bar(open.Add(90*time.Minute), open.Add(150*time.Minute), "KRX_AFTER"),
			bar(open.Add(3*time.Hour), open.Add(4*time.Hour), "KRX_REGULAR"),
		}}, nil
	})
	s := predServer(t, Options{Predictions: &memStore{}, StoredChart: stored})
	args := map[string]any{"symbol": "KRX:005930", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339), "count": 1}
	bars := decodeContent[barsUntilOut](t, s.call(t, "chart_bars_until", args))
	if len(bars.Bars) != 1 || !bars.Bars[0].OpenAt.Equal(open) {
		t.Fatalf("latest regular bar: %+v", bars)
	}
	delete(args, "count")
	structure := decodeContent[structureUntilOut](t, s.call(t, "chart_structure_until", args))
	if structure.Meta.BarsUsed != 1 || !structure.Meta.LastBarTime.Equal(open) {
		t.Fatalf("regular structure: %+v", structure)
	}
}

func TestStockPracticeRecognizesMissingSessionBucket(t *testing.T) {
	open := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	cutoff := open.Add(3 * time.Hour)
	for _, partial := range []bool{true, false} {
		name := "missing bucket"
		if partial {
			name = "partial bucket"
		}
		t.Run(name, func(t *testing.T) {
			bar := func(offset time.Duration, complete bool) chartseries.Bar {
				return chartseries.Bar{Row: chartseries.Row{At: open.Add(offset), Venue: "KRX", Segment: "KRX_REGULAR",
					Open: "1", High: "2", Low: "1", Close: "1"}, End: open.Add(offset + time.Hour), Complete: complete}
			}
			stored := storedChartFunc(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
				if q.TF == "1d" {
					daily := bar(0, true)
					daily.Segment = ""
					return chartseries.Result{Bars: []chartseries.Bar{daily}}, nil
				}
				rows := []chartseries.Bar{bar(0, true), bar(2*time.Hour, true)}
				if partial {
					rows = []chartseries.Bar{bar(0, true), bar(time.Hour, false), bar(2*time.Hour, true)}
				}
				return chartseries.Result{Bars: rows}, nil
			})
			s := predServer(t, Options{Predictions: &memStore{}, StoredChart: stored})
			args := map[string]any{"symbol": "KRX:005930", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339)}
			bars := decodeContent[barsUntilOut](t, s.call(t, "chart_bars_until", args))
			if len(bars.Bars) != 2 || (bars.SkippedUnknown == 1) != partial {
				t.Errorf("closed bars and coverage: %+v", bars)
			}
			structure := s.call(t, "chart_structure_until", args)
			if !structure.IsError || !strings.Contains(structure.text(), codeIncompleteHistory) {
				t.Fatalf("structure across a coverage hole: %s", structure.text())
			}
		})
	}
}

func TestStockPracticeKRXClosingAuctionAndDelayedSession(t *testing.T) {
	previousClose := time.Date(2026, 11, 18, 6, 30, 0, 0, time.UTC)
	delayedOpen := previousClose.Add(18*time.Hour + 30*time.Minute)
	cutoff := delayedOpen.Add(6*time.Hour + 30*time.Minute)
	for _, step := range []time.Duration{time.Hour, 4 * time.Hour} {
		t.Run(step.String(), func(t *testing.T) {
			var rows []chartseries.Row
			addSession := func(from, close time.Time) {
				for at := from; at.Before(close.Add(-10 * time.Minute)); at = at.Add(time.Minute) {
					rows = append(rows, chartseries.Row{At: at, Venue: "KRX", Segment: "KRX_REGULAR",
						Open: "1", High: "2", Low: "1", Close: "1", Volume: "1"})
				}
			}
			addSession(previousClose.Add(-2*time.Hour-30*time.Minute), previousClose)
			addSession(delayedOpen, cutoff)
			stored := storedChartFunc(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
				if q.TF == "1d" {
					return chartseries.Result{}, nil
				}
				bars, _ := chartseries.Aggregate(q, rows, step, nil, time.Time{})
				return chartseries.Result{Bars: bars}, nil
			})
			s := predServer(t, Options{Predictions: &memStore{}, StoredChart: stored})
			args := map[string]any{"symbol": "KRX:005930", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339)}
			wantBars := 10
			if step == 4*time.Hour {
				args["tf"], wantBars = "4h", 3
			}
			bars := decodeContent[barsUntilOut](t, s.call(t, "chart_bars_until", args))
			if len(bars.Bars) != wantBars || bars.SkippedUnknown != 0 ||
				!bars.Bars[len(bars.Bars)-1].CloseAt.Equal(cutoff) {
				t.Fatalf("auction and shifted closing bars: %+v", bars)
			}
			out := decodeContent[structureUntilOut](t, s.call(t, "chart_structure_until", args))
			if out.Meta.BarsUsed != wantBars {
				t.Fatalf("structure across delayed open: %+v", out)
			}
		})
	}
}
