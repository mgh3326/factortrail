package mcp

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/getbars"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func TestStoredQuizBarTreatsIncompleteChartWindowAsUndetermined(t *testing.T) {
	open := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	bar, err := storedQuizBar(context.Background(), nil, structureChartSource{incomplete: open}, nil, "BINANCE:BTCUSDT", "4h", open)
	if err != nil || bar != (predictions.QuizBar{}) {
		t.Fatalf("storedQuizBar = %+v, %v; want empty undetermined range", bar, err)
	}
	_, err = storedQuizBar(context.Background(), nil, unavailableQuizChart{chartapi.ErrUnavailable}, nil, "BINANCE:BTCUSDT", "4h", open)
	if err == nil || !strings.Contains(err.Error(), codeUpstream) {
		t.Fatalf("chart read error = %v, want %s", err, codeUpstream)
	}
}

type limitedQuizKlines struct {
	rows  []binancepublic.Kline
	calls []int
}

func (r *limitedQuizKlines) ClosedUntil(_ context.Context, _, _ string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	r.calls = append(r.calls, count)
	if count > binancepublic.MaxCount {
		return nil, binancepublic.ErrInvalid
	}
	var eligible []binancepublic.Kline
	for _, row := range r.rows {
		if !row.Close.After(cutoff) && row.Open.Before(cutoff) {
			eligible = append(eligible, row)
		}
	}
	sort.Slice(eligible, func(i, j int) bool { return eligible[i].Open.Before(eligible[j].Open) })
	if len(eligible) > count {
		eligible = eligible[len(eligible)-count:]
	}
	return eligible, nil
}

func TestStoredQuizBarsRangePagesBinanceAtReaderLimit(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	var rows []binancepublic.Kline
	for i := 0; i < 753; i++ {
		open := start.Add(time.Duration(i) * 4 * time.Hour)
		rows = append(rows, binancepublic.Kline{Open: open, Close: open.Add(4 * time.Hour), O: "100", H: "101", L: "99", C: "100"})
	}
	reader := &limitedQuizKlines{rows: rows}
	bars, err := storedQuizBarsRange(context.Background(), nil, nil, reader, "BINANCE:BTCUSDT", "12h", start, start.Add(251*12*time.Hour))
	if err != nil || len(bars) != 251 {
		t.Fatalf("range returned %d bars, %v", len(bars), err)
	}
	if len(reader.calls) != 2 || reader.calls[0] != binancepublic.MaxCount || reader.calls[1] != 253 {
		t.Fatalf("ClosedUntil counts = %v, want [500 253]", reader.calls)
	}
	for i, bar := range bars {
		if bar.Low != "99" || bar.High != "101" || bar.NoTrade {
			t.Fatalf("bar %d = %+v", i, bar)
		}
	}
}

func TestStoredQuizBarsRangeUsesUpbitCoverageNoTradeMarker(t *testing.T) {
	open := time.Date(2026, 3, 1, 4, 0, 0, 0, time.UTC)
	reader := barsFunc(func(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error) {
		return page(map[string]any{
			"symbol": "KRW-BTC", "market": "crypto", "time": open.Format(time.RFC3339),
			"open_price": nil, "high_price": nil, "low_price": nil, "close_price": nil,
			"quantity": nil, "currency": "KRW", "unit": "base_asset", "venue": "upbit",
			"coverage_reason": autotrader.NoTradeMinutes,
		}), nil
	})
	bars, err := storedQuizBarsRange(context.Background(), reader, nil, nil, "UPBIT:BTCKRW", "1h", open, open.Add(time.Hour))
	if err != nil || len(bars) != 1 || !bars[0].NoTrade {
		t.Fatalf("Upbit no-trade range = %+v, %v", bars, err)
	}
}

func TestStoredQuizBarsRangePagesLongUpbitDailyWindow(t *testing.T) {
	start := time.Date(2022, 1, 1, 0, 0, 0, 0, time.UTC)
	var spans []int
	reader := barsFunc(func(_ context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
		span := int(q.To.Time.Sub(q.From.Time)/(24*time.Hour)) + 1
		spans = append(spans, span)
		var rows []map[string]any
		for day := q.From.Time; !day.After(q.To.Time); day = day.Add(24 * time.Hour) {
			rows = append(rows, map[string]any{
				"symbol": "KRW-BTC", "market": "crypto", "time": day.Format(time.RFC3339),
				"open_price": "100", "high_price": "101", "low_price": "99", "close_price": "100",
				"quantity": "1", "currency": "KRW", "unit": "base_asset", "venue": "upbit",
			})
		}
		return page(rows...), nil
	})
	bars, err := storedQuizBarsRange(context.Background(), reader, nil, nil, "UPBIT:BTCKRW", "1d", start, start.Add(1500*24*time.Hour))
	if err != nil || len(bars) != 1500 {
		t.Fatalf("daily range returned %d bars, %v", len(bars), err)
	}
	if len(spans) != 5 || spans[0] != getbars.WindowDays("1d") || spans[4] > getbars.WindowDays("1d") {
		t.Fatalf("upbit read windows = %v, want five windows no longer than %d days", spans, getbars.WindowDays("1d"))
	}
}

// TestQuizSaveVerifiesBinanceBarsWithoutChartAPI: with no chart API configured,
// quiz_question_save verifies BINANCE bars with the Binance klines reader
// chart_bars_until uses, the reader a retro MCP with the stored and
// predictions DSNs only has. Synthetic bars; no network.
func TestQuizSaveVerifiesBinanceBarsWithoutChartAPI(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	rows := [][4]string{{"10", "11", "9", "10"}, {"10", "11", "9", "10"}, {"10", "11", "9", "10"}}
	klines := &structureKlines{rows: map[string][]binancepublic.Kline{"4h": klinesOf(start, 4*time.Hour, rows...)}}

	store := &comparisonQuizFixture{}
	s := predServer(t, Options{Quiz: store, Predictions: &memStore{}, Klines: klines})
	args := syntheticQuizSave()
	args["author"] = "writer-a"
	out := decode[predictions.QuizView](t, s.call(t, "quiz_question_save", args))
	if out.ID != 1 || store.saved.Symbol != "BINANCE:BTCUSDT" || len(store.questions) != 1 {
		t.Fatalf("view = %+v, saved = %+v", out, store.saved)
	}

	// A 12h bar is still cited from its three 4h bars.
	twelve := syntheticQuizSave()
	twelve["author"], twelve["tf"], twelve["cutoff_at"] = "writer-a", "12h", "2026-03-01T12:00:00Z"
	decode[predictions.QuizView](t, s.call(t, "quiz_question_save", twelve))
	if len(store.questions) != 2 {
		t.Fatalf("12h save stored %d questions, want 2", len(store.questions))
	}

	// A constituent bar that has not closed by cutoff is still refused.
	unclosed := syntheticQuizSave()
	unclosed["author"], unclosed["cutoff_at"] = "writer-a", "2026-03-01T03:59:59Z"
	if tr := s.call(t, "quiz_question_save", unclosed); !tr.IsError || !strings.Contains(tr.text(), "no stored closed bar") {
		t.Fatalf("unclosed bar accepted: %s", tr.text())
	}
	// So is a 12h citation with one of its three 4h bars missing.
	short := &structureKlines{rows: map[string][]binancepublic.Kline{"4h": klinesOf(start, 4*time.Hour, rows[:2]...)}}
	missing := predServer(t, Options{Quiz: &comparisonQuizFixture{}, Predictions: &memStore{}, Klines: short})
	if tr := missing.call(t, "quiz_question_save", twelve); !tr.IsError || !strings.Contains(tr.text(), "no stored closed bar") {
		t.Fatalf("incomplete 12h citation accepted: %s", tr.text())
	}
}

// TestQuizSaveBinanceKlinesReaderFailure: a failed Binance read is an upstream
// error, not a refused save counted against the writer.
func TestQuizSaveBinanceKlinesReaderFailure(t *testing.T) {
	store := &comparisonQuizFixture{}
	s := predServer(t, Options{Quiz: store, Predictions: &memStore{}, Klines: failingKlines{}})
	args := syntheticQuizSave()
	args["author"] = "writer-a"
	tr := s.call(t, "quiz_question_save", args)
	if !tr.IsError || !strings.HasPrefix(tr.text(), codeUpstream+" · ") || len(store.refused) != 0 || len(store.questions) != 0 {
		t.Fatalf("save returned %q, refusals = %v, questions = %d", tr.text(), store.refused, len(store.questions))
	}
}

// TestQuizSaveStillRefusesSymbolsNoReaderServes: not_configured stays for a
// market whose reader is absent.
func TestQuizSaveStillRefusesSymbolsNoReaderServes(t *testing.T) {
	for _, tc := range []struct{ name, symbol string }{
		{"binance without klines", "BINANCE:BTCUSDT"},
		{"upbit without retro", "UPBIT:BTCKRW"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &comparisonQuizFixture{}
			s := predServer(t, Options{Quiz: store, Predictions: &memStore{}})
			args := syntheticQuizSave()
			args["author"], args["symbol"] = "writer-a", tc.symbol
			tr := s.call(t, "quiz_question_save", args)
			if !tr.IsError || !strings.HasPrefix(tr.text(), codeNotConfigured+" · ") || len(store.questions) != 0 {
				t.Fatalf("save returned %q, questions = %d", tr.text(), len(store.questions))
			}
		})
	}
}

// TestStoredQuizBarReadsBinanceKlines: the reveal's bar lookup reads BINANCE
// from the same klines reader, with 12h cited from three 4h bars. A bar a
// configured reader does not hold gives an empty range; a reader that is not
// configured for the symbol's exchange is an error.
func TestStoredQuizBarReadsBinanceKlines(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	klines := &structureKlines{rows: map[string][]binancepublic.Kline{
		"4h": klinesOf(start, 4*time.Hour,
			[4]string{"10", "12", "8", "11"}, [4]string{"11", "13", "9", "12"}, [4]string{"12", "14", "10", "13"}),
	}}
	bar, err := storedQuizBar(context.Background(), nil, nil, klines, "BINANCE:BTCUSDT", "4h", start.Add(4*time.Hour))
	if err != nil || bar.Low != "9" || bar.High != "13" {
		t.Fatalf("4h bar = %+v, %v", bar, err)
	}
	bar, err = storedQuizBar(context.Background(), nil, nil, klines, "BINANCE:BTCUSDT", "12h", start)
	if err != nil || bar.Low != "8" || bar.High != "14" {
		t.Fatalf("12h bar = %+v, %v", bar, err)
	}
	missing, err := storedQuizBar(context.Background(), nil, nil, klines, "BINANCE:BTCUSDT", "4h", start.Add(24*time.Hour))
	if err != nil || missing.Low != "" || missing.High != "" {
		t.Fatalf("missing bar = %+v, %v", missing, err)
	}
	for _, tc := range []struct {
		symbol, exchange, reader string
		klines                   KlineReader
	}{
		{"BINANCE:BTCUSDT", "BINANCE", "Binance public klines", nil},
		{"UPBIT:BTCKRW", "UPBIT", "AT retro (get_bars)", klines},
	} {
		_, err := storedQuizBar(context.Background(), nil, nil, tc.klines, tc.symbol, "4h", start)
		var missing *predictions.MissingQuizBarReaderError
		if !errors.As(err, &missing) || missing.Exchange != tc.exchange || missing.Reader() != tc.reader {
			t.Errorf("missing %s reader = %v", tc.exchange, err)
		}
	}
}

// TestQuizSaveLevelToleranceInKey: a level key's tolerance_pct is accepted as a
// JSON number or decimal string above 0 to 5 and stored as the canonical
// decimal string the grading reads.
func TestQuizSaveLevelToleranceInKey(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	klines := &structureKlines{rows: map[string][]binancepublic.Kline{
		"4h": klinesOf(start, 4*time.Hour, [4]string{"10", "11", "9", "10"}),
	}}
	for _, tc := range []struct {
		name      string
		tolerance any
		want      string
		refused   bool
	}{
		{"number", 0.5, `"tolerance_pct":"0.5"`, false},
		{"number 2", 2, `"tolerance_pct":"2"`, false},
		{"string", "1.5", `"tolerance_pct":"1.5"`, false},
		{"legacy string zero", "0", `"tolerance_pct":"0"`, false},
		{"default", nil, `"tolerance_pct":"0.5"`, false},
		{"zero", 0, "", true},
		{"above five", 5.01, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &comparisonQuizFixture{}
			s := predServer(t, Options{Quiz: store, Predictions: &memStore{}, Klines: klines})
			args := syntheticQuizSave()
			args["author"] = "writer-a"
			item := args["items"].([]map[string]any)[0]
			key := map[string]any{"field": "entry", "price": "11"}
			if tc.tolerance != nil {
				key["tolerance_pct"] = tc.tolerance
			}
			item["answer_key"] = key
			tr := s.call(t, "quiz_question_save", args)
			if tc.refused {
				if !tr.IsError || !slices.Contains(store.refused, "writer-a") || len(store.questions) != 0 {
					t.Fatalf("save returned %q, refusals = %v", tr.text(), store.refused)
				}
				return
			}
			if tr.IsError {
				t.Fatalf("save refused: %s", tr.text())
			}
			// The store normalizes the question it receives, so the key is checked
			// as stored, not as the handler passed it.
			if len(store.questions) != 1 {
				t.Fatalf("questions saved = %d, want 1", len(store.questions))
			}
			if got := string(store.questions[0].Items[0].AnswerKey); !strings.Contains(got, tc.want) {
				t.Fatalf("stored key = %s, want %s", got, tc.want)
			}
		})
	}
}
