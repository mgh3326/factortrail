package mcp

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// unattributedRow is a stored candle that names no venue.
func unattributedRow(open time.Time) map[string]any {
	row := upbitRow(open, "100.5", false)
	row["venue"] = nil
	return row
}

// upbitPublicFake answers the public candle read. "has" serves every daily
// open, "without" serves as many candles as asked but never missing, "empty"
// serves none and "failed" refuses the request.
func upbitPublicFake(answer string, missing time.Time) *upbitCandles {
	return newUpbitCandles(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch answer {
		case "failed":
			return upbitHTTPResponse(http.StatusInternalServerError, ""), nil
		case "empty":
			return upbitHTTPResponse(http.StatusOK, "[]"), nil
		}
		end, err := time.Parse(time.RFC3339, req.URL.Query().Get("to"))
		if err != nil {
			return nil, err
		}
		count, err := strconv.Atoi(req.URL.Query().Get("count"))
		if err != nil {
			return nil, err
		}
		var rows []string
		for open := end.AddDate(0, 0, -1); len(rows) < count; open = open.AddDate(0, 0, -1) {
			if answer != "without" || !open.Equal(missing) {
				rows = append(rows, syntheticUpbitCandle(open))
			}
		}
		return upbitHTTPResponse(http.StatusOK, "["+strings.Join(rows, ",")+"]"), nil
	}))
}

// The stored read cannot attribute one daily open. The chart tools ask Upbit
// public for it before they decide what the open is.
func TestUpbitUnattributedOpenInChartTools(t *testing.T) {
	cutoff := time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC)
	gap := cutoff.AddDate(0, 0, -30) // well before the last closed week
	for _, tc := range []struct {
		name, public string
		noBars       bool
		// chart_bars_until
		code, note string
		gapBar     bool
		skipped    int
		// chart_structure_until
		structureCode string
		firstBar      time.Time
	}{
		{name: "public has the candle", public: "has", gapBar: true, firstBar: cutoff.AddDate(0, 0, -500)},
		{name: "public answers without it", public: "without", skipped: 1, firstBar: cutoff.AddDate(0, 0, -501)},
		{name: "public fails, other bars", public: "failed", note: "Upbit public candles could not be read", skipped: 1, structureCode: codeIncompleteHistory},
		{name: "public fails, no bars", public: "failed", noBars: true, code: codeUpstream, structureCode: codeUpstream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retro := &fakeRetro{get: func(q *autotrader.GetBarsParams) autotrader.Result {
				if tc.noBars {
					return page(unattributedRow(gap))
				}
				result := completeUpbitFixture(q)
				for _, row := range result["data"].([]any) {
					if row := row.(map[string]any); row["time"] == gap.Format(time.RFC3339) {
						row["venue"] = nil
					}
				}
				return result
			}}
			s := predServer(t, Options{Retro: retro, Predictions: &memStore{}, upbit: upbitPublicFake(tc.public, gap)})
			args := map[string]any{"symbol": "UPBIT:BTCKRW", "tf": "1d", "cutoff": cutoff.Format(time.RFC3339), "count": 40}

			result := s.call(t, "chart_bars_until", args)
			if tc.code != "" {
				if !result.IsError || !strings.HasPrefix(result.text(), tc.code+" · ") {
					t.Errorf("chart_bars_until = %s, want %s", result.text(), tc.code)
				}
			} else {
				var out barsUntilOut
				if err := json.Unmarshal(result.StructuredContent, &out); result.IsError || err != nil {
					t.Errorf("chart_bars_until: %s (%v)", result.text(), err)
				} else {
					gapBar := false
					for _, bar := range out.Bars {
						if bar.OpenAt.Equal(gap) {
							gapBar = bar.Source == "upbit_api"
						}
					}
					if len(out.Bars) != 40 || gapBar != tc.gapBar || out.SkippedUnknown != tc.skipped ||
						(out.Note == "") != (tc.note == "") || !strings.Contains(out.Note, tc.note) {
						t.Errorf("chart_bars_until: bars=%d gap bar=%v skipped=%d note=%q", len(out.Bars), gapBar, out.SkippedUnknown, out.Note)
					}
				}
			}

			delete(args, "count")
			result = s.call(t, "chart_structure_until", args)
			if tc.structureCode != "" {
				if !result.IsError || !strings.HasPrefix(result.text(), tc.structureCode+" · ") {
					t.Errorf("chart_structure_until = %s, want %s", result.text(), tc.structureCode)
				}
				return
			}
			var out structureUntilOut
			if err := json.Unmarshal(result.StructuredContent, &out); result.IsError || err != nil {
				t.Errorf("chart_structure_until: %s (%v)", result.text(), err)
			} else if out.Meta.BarsUsed != structureHTFBars || out.Meta.FirstBarTime == nil || !out.Meta.FirstBarTime.Equal(tc.firstBar) {
				t.Errorf("chart_structure_until coverage: %+v", out.Meta)
			}
		})
	}
}

// chart_structure_until goes on without a daily series that has no bars, but
// not when a daily open is still unresolved. The 4h series is complete from
// stored bars, so only the daily series depends on the public read.
func TestUpbitStructureUnattributedDailyWithoutBars(t *testing.T) {
	cutoff := time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC)
	gap := cutoff.AddDate(0, 0, -30)
	for _, tc := range []struct{ name, public, code string }{
		{name: "public answers without it", public: "empty", code: codeIncompleteHistory},
		{name: "public fails", public: "failed", code: codeUpstream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retro := &fakeRetro{get: func(q *autotrader.GetBarsParams) autotrader.Result {
				if q.Tf == "1d" {
					return page(unattributedRow(gap))
				}
				return completeUpbitFixture(q)
			}}
			s := predServer(t, Options{Retro: retro, Predictions: &memStore{}, upbit: upbitPublicFake(tc.public, gap)})
			result := s.call(t, "chart_structure_until", map[string]any{
				"symbol": "UPBIT:BTCKRW", "tf": "4h", "cutoff": cutoff.Format(time.RFC3339),
			})
			if !result.IsError || !strings.HasPrefix(result.text(), tc.code+" · ") {
				t.Errorf("chart_structure_until = %s, want %s", result.text(), tc.code)
			}
		})
	}
}
