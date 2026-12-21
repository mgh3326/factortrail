package mcp

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func TestStoredQuizBarTreatsIncompleteChartWindowAsUndetermined(t *testing.T) {
	open := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	src := structureChartSource{incomplete: open}
	bar, err := storedQuizBar(context.Background(), nil, src, nil, "BINANCE:BTCUSDT", "4h", open)
	if err != nil || bar != (predictions.QuizBar{}) {
		t.Fatalf("storedQuizBar = %+v, %v; want empty undetermined range", bar, err)
	}
	_, err = storedQuizBar(context.Background(), nil, unavailableQuizChart{chartapi.ErrUnavailable}, nil, "BINANCE:BTCUSDT", "4h", open)
	if err == nil || !strings.Contains(err.Error(), codeUpstream) {
		t.Fatalf("chart read error = %v, want %s", err, codeUpstream)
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
	if _, err := storedQuizBar(context.Background(), nil, nil, nil, "BINANCE:BTCUSDT", "4h", start); err == nil || !strings.HasPrefix(err.Error(), codeNotConfigured+" · ") {
		t.Fatalf("missing Binance reader = %v", err)
	}
	if _, err := storedQuizBar(context.Background(), nil, nil, klines, "UPBIT:BTCKRW", "4h", start); err == nil || !strings.HasPrefix(err.Error(), codeNotConfigured+" · ") {
		t.Fatalf("missing Upbit reader = %v", err)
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
			if got := string(store.saved.Items[0].AnswerKey); !strings.Contains(got, tc.want) {
				t.Fatalf("stored key = %s, want %s", got, tc.want)
			}
		})
	}
}
