package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/getbars"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestLatestSymbolToolReturnsPartialThenCompleteAndAuthFailure(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/trading/api/research-minutes/latest" || r.URL.Query().Get("session") != "NXT_PRE" {
			t.Errorf("unexpected request %s", r.URL)
		}
		const prefix = `"key":{"market":"kr","symbol":"066570","venue":"NTX","session":"NXT_PRE"},"read_at":"2026-11-30T05:12:02Z",`
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(w, `{`+prefix+`"quote":{"status":"ok","price":"164600"},"minute_read":{"status":"partial","state":"partial","request_id":"later","request_state":"queued"},"provider_calls":1}`)
		case 2:
			fmt.Fprint(w, `{`+prefix+`"quote":{"status":"ok"},"minute_read":{"status":"ok","state":"complete"},"provider_calls":0}`)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer up.Close()
	latest, err := autotrader.NewMinuteRequests(up.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewHandler(Options{Profile: "retro", Latest: latest})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	mcp := &retroServer{mcp: srv}
	input := args(map[string]string{"market": "kr", "symbol": "066570", "venue": "NTX", "session": "NXT_PRE"})
	for i, want := range []string{`"request_state":"queued"`, `"state":"complete"`, "auth_failure · 인증 실패"} {
		result := mcp.call(t, "latest_symbol", input)
		text := result.text()
		if len(result.StructuredContent) > 0 {
			text = compact(t, result.StructuredContent)
		}
		if result.IsError != (i == 2) || !strings.Contains(text, want) {
			t.Fatalf("call %d: %+v", i+1, result)
		}
		if i == 0 && (!strings.Contains(text, "164600") || !strings.Contains(text, `"provider_calls":1`)) {
			t.Fatalf("partial result lost quote or call count: %s", text)
		}
	}
}

type minuteRetroFixture struct {
	Retro
	unavailable bool
}

func (fixture minuteRetroFixture) GetBars(_ context.Context, _ *autotrader.GetBarsParams) (autotrader.Result, error) {
	if fixture.unavailable {
		return autotrader.Result{"data": []autotrader.BarRow{}, "unknowns": []map[string]string{
			{"field": "data", "reason": "unavailable"},
		}}, nil
	}
	return autotrader.Result{"data": []map[string]string{
		{"time": "2026-11-30T05:00:00Z", "first_received_at": "2026-11-30T05:01:00Z", "close_price": "164600"},
		{"time": "2026-11-30T05:01:00Z", "first_received_at": "2026-11-30T05:11:00Z", "close_price": "164700"},
		{"time": "2026-11-30T05:10:00Z", "first_received_at": "2026-11-30T05:11:00Z", "close_price": "164800"},
	}}, nil
}

func TestRetrospectiveSymbolToolKeepsLateBarsOutOfCutoffData(t *testing.T) {
	handler, err := NewHandler(Options{Profile: "retro", Retro: minuteRetroFixture{}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	mcp := &retroServer{mcp: srv}
	result := mcp.call(t, "retro_symbol_minutes", args(map[string]string{
		"market": "kr", "symbol": "066570", "from": "2026-11-30", "to": "2026-11-30", "cutoff": "2026-11-30T05:10:00Z",
	}))
	var view autotrader.RetrospectiveMinutes
	if result.IsError || json.Unmarshal(result.StructuredContent, &view) != nil {
		t.Fatalf("retro tool result: %+v", result)
	}
	if len(view.Data) != 1 || view.Data[0].ClosePrice == nil || *view.Data[0].ClosePrice != "164600" ||
		len(view.Restored) != 1 || view.Restored[0].ClosePrice == nil || *view.Restored[0].ClosePrice != "164700" ||
		view.RestoredLabel != "사후 복원" {
		t.Fatalf("unexpected cutoff evidence: %+v", view)
	}
}

func TestRetrospectiveSymbolToolReportsDataLevelFailure(t *testing.T) {
	handler, err := NewHandler(Options{Profile: "retro", Retro: minuteRetroFixture{unavailable: true}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	mcp := &retroServer{mcp: srv}
	result := mcp.call(t, "retro_symbol_minutes", args(map[string]string{
		"market": "kr", "symbol": "066570", "from": "2026-11-30", "to": "2026-11-30", "cutoff": "2026-11-30T05:10:00Z",
	}))
	if !result.IsError || !strings.Contains(result.text(), "provider_error") {
		t.Fatalf("envelope failure result: %+v", result)
	}
}

// cappedRetro serves retro_symbol_minutes from the direct reader, so the row
// cap and its envelope marks are the real ones.
type cappedRetro struct {
	Retro
	rows int
}

func (c cappedRetro) ReadGetBars(context.Context, getbars.StoreQuery) (getbars.StoreData, error) {
	start := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	source, batch := "synthetic", "live"
	bars := make([]getbars.MinuteBar, c.rows)
	for i := range bars {
		at := start.Add(time.Duration(i) * time.Minute)
		received := at.Add(time.Minute)
		bars[i] = getbars.MinuteBar{Time: at, Source: &source, RetrievedAt: &received, BatchID: &batch}
	}
	return getbars.StoreData{Minutes: bars, Earliest: &start}, nil
}

func (c cappedRetro) GetBars(ctx context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
	return getbars.Reader{Store: c}.GetBars(ctx, q)
}

func TestRetrospectiveMinutesReportsCappedReadAsIncomplete(t *testing.T) {
	for _, tc := range []struct {
		rows   int
		capped bool
	}{{4999, false}, {5000, true}} {
		t.Run(fmt.Sprint(tc.rows), func(t *testing.T) {
			handler, err := NewHandler(Options{Profile: "retro", Retro: cappedRetro{rows: tc.rows}})
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(handler)
			defer srv.Close()
			mcp := &retroServer{mcp: srv}
			input := map[string]string{
				"market": "kr", "symbol": "066570", "from": "2026-11-02", "to": "2026-11-20", "cutoff": "2026-11-21T00:00:00Z",
			}
			served, pages := 0, 0
			// Every page carries the mark, the last one (no next_cursor) included.
			for {
				result := mcp.call(t, "retro_symbol_minutes", args(input))
				var view map[string]json.RawMessage
				if result.IsError || json.Unmarshal(result.StructuredContent, &view) != nil {
					t.Fatalf("retro tool result: %s", result.text())
				}
				var data []autotrader.BarRow
				if err := json.Unmarshal(view["data"], &data); err != nil {
					t.Fatal(err)
				}
				served, pages = served+len(data), pages+1
				total, hasTotal := view["total"]
				unknowns, hasUnknowns := view["unknowns"]
				if tc.capped {
					want := `[{"field":"data","reason":"incomplete_evidence"},{"field":"total","reason":"count_unavailable"}]`
					if !hasTotal || string(total) != "null" || compact(t, unknowns) != want {
						t.Fatalf("page %d: total=%s unknowns=%s", pages, total, unknowns)
					}
				} else if hasTotal || hasUnknowns {
					t.Fatalf("page %d of a complete read changed shape: %s", pages, result.StructuredContent)
				}
				var next string
				if raw, ok := view["next_cursor"]; !ok {
					break
				} else if err := json.Unmarshal(raw, &next); err != nil {
					t.Fatal(err)
				}
				input["cursor"] = next
			}
			if served != tc.rows || pages != 50 {
				t.Fatalf("served %d rows in %d pages, want %d", served, pages, tc.rows)
			}
		})
	}
}
