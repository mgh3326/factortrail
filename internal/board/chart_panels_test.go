package board

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/autotrader/fake"
)

func TestChartPanelsPointInTime(t *testing.T) {
	upstream := newChartUpstream(t)
	bars := upstream.Override
	var reads atomic.Int32
	upstream.Override = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/trading/api/research-minutes/market-context" {
			bars(w, r)
			return
		}
		reads.Add(1)
		cutoff, err := time.Parse(time.RFC3339, r.URL.Query().Get("as_of"))
		if err != nil || r.URL.Query().Get("symbol") != "KRW-BTC" {
			t.Error("market-context request did not use the chart symbol and bar cutoff")
		}
		funding := at.MarketContextPart{Status: "backfilled", Backfilled: true, Items: []map[string]any{
			panelFixtureItem(cutoff, cutoff.Add(time.Second), "funding_rate", "0.03"),
		}}
		if cutoff.Hour() == 1 || cutoff.Hour() == 3 {
			funding.Status, funding.Backfilled = "ok", false
			funding.Items = append(funding.Items, panelFixtureItem(cutoff.Add(time.Second), cutoff, "funding_rate", "0.02"))
			funding.Items = append(funding.Items, panelFixtureItem(cutoff, cutoff, "funding_rate", "-0.001"))
		}
		oi := at.MarketContextPart{Status: "ok", Items: []map[string]any{
			panelFixtureItem(cutoff, cutoff, "open_interest", "0"),
		}}
		_ = json.NewEncoder(w).Encode(at.MarketContext{Market: "crypto", FundingRate: funding, OpenInterest: oi})
	}
	client, err := at.NewMinuteRequests(upstream.URL, chartToken)
	if err != nil {
		t.Fatal(err)
	}
	h := chartHandler(t, upstream, WithPriceMinutes(client, nil, nil))
	const path = "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h"
	body := request(t, h, "GET", path, false, 200)
	var price chartPoll
	if err := json.Unmarshal([]byte(body), &price); err != nil {
		t.Fatal(err)
	}
	volume := price.Data.Panes[0].Series[0].Points
	if len(volume) != len(price.Data.Bars) || volume[0].Value == nil || *volume[0].Value != 1 || volume[6].Value != nil {
		t.Fatalf("volume should preserve the same bar values and gaps: %+v", volume)
	}
	first := request(t, h, "GET", path+"&panels=context", false, 200)
	if !strings.Contains(first, `"pending":true`) || reads.Load() > 4 {
		t.Fatalf("cold response must return immediately with at most four scheduled reads, got %d reads", reads.Load())
	}
	body = awaitChartPanels(t, h, path+"&panels=context")
	cachedReads := reads.Load()
	_ = request(t, h, "GET", path+"&panels=context", false, 200)
	if reads.Load() != cachedReads {
		t.Fatal("poll repeated reads for already cached closes")
	}
	var extra struct{ Panes []chartPane }
	if err := json.Unmarshal([]byte(body), &extra); err != nil {
		t.Fatal(err)
	}
	funding, oi := extra.Panes[0], extra.Panes[1]
	points := funding.Series[0].Points
	if len(points) != 2 || points[0].Time != volume[0].Time || points[1].Time != volume[2].Time ||
		*points[0].Value != -0.1 || funding.Statuses[1].Status != "backfilled" {
		t.Fatalf("funding must leave the middle slot blank and exclude late values: %+v", funding)
	}
	points = oi.Series[0].Points
	if points[0].Value == nil || *points[0].Value != 0 || oi.LastReceived == nil {
		t.Fatalf("observed zero and receipt must survive: %+v", oi)
	}
	for _, p := range extra.Panes[2:] {
		if p.HiddenReason == "" || len(p.Series) != 0 {
			t.Fatalf("unsupported pane should have a reason and no series: %+v", p)
		}
	}
}

func panelFixtureItem(event, receipt time.Time, field, value string) map[string]any {
	return map[string]any{
		"event_time": event.Format(time.RFC3339), "known_at": receipt.Format(time.RFC3339), field: value,
	}
}

func TestChartPanelsKRRevisionAndFallback(t *testing.T) {
	start := time.Date(2026, 1, 2, 15, 0, 0, 0, kst)
	close := start.Add(30 * time.Minute)
	if got := panelBarClose(start, close, time.Hour); !got.Equal(close) {
		t.Fatalf("truncated bucket close = %s", got)
	}
	early := panelFixtureItem(close, close, "total_net_amount", "40")
	early["market"], early["venue"], early["basis"] = "KOSPI", "KRX", "tentative"
	late := panelFixtureItem(close, close.Add(time.Minute), "total_net_amount", "50")
	late["market"], late["venue"], late["basis"] = "KOSPI", "KRX", "confirmed"
	symbol := panelFixtureItem(close, close.Add(time.Minute), "foreign_net", "120")
	market := panelFixtureItem(close, close, "market", "KOSPI")
	market["groups"] = []any{map[string]any{"investor_code": "9000", "basis": "tentative", "net_amount": "10000", "first_received_at": close.Format(time.RFC3339)}}
	data := chartData{Market: "kr", Panes: append([]chartPane{{ID: "volume"}}, contextPanes("kr")...)}
	response := at.MarketContext{
		ProgramTrading:     at.MarketContextPart{Status: "ok", Items: []map[string]any{late, early}},
		SymbolInvestorFlow: at.MarketContextPart{Status: "ok", Items: []map[string]any{symbol}},
		MarketInvestorFlow: at.MarketContextPart{Status: "ok", Items: []map[string]any{market}},
	}
	data.addContext(start.Unix(), close, response)
	data.addContext(start.Add(time.Hour).Unix(), close.Add(time.Hour), response)
	got := data.Panes[5].Series[0].Points
	if len(got) != 2 || got[0].Badge != "잠정" || *got[0].Value != 40 || got[1].Badge != "확정" || *got[1].Value != 50 {
		t.Fatalf("program revision should change only after receipt: %+v", got)
	}
	if got := data.Panes[4].Series[0].Points; len(got) != 1 || got[0].Badge != "잠정" || *got[0].Value != 10000 {
		t.Fatalf("market fallback allowed only while symbol row is unavailable: %+v", got)
	}
	if got := data.Panes[3].Series[0].Points; len(got) != 1 || *got[0].Value != 120 {
		t.Fatalf("symbol row should begin after receipt: %+v", got)
	}
	nextSession := close.Add(19 * time.Hour)
	data.addContext(nextSession.Add(-time.Hour).Unix(), nextSession, response)
	if got := data.Panes[5].Series[0].Points; len(got) != 2 {
		t.Fatalf("previous-session program row must leave the following session blank: %+v", got)
	}
	if p := data.Panes[4]; len(p.Series[0].Points) != 1 || p.Note != "장중 수급 미제공(AT 계약 없음)" {
		t.Fatalf("intraday flow should stay blank with the API limitation stated: %+v", p)
	}
}

func TestChartPanelsAPIUnavailable(t *testing.T) {
	h := chartHandler(t, newChartUpstream(t))
	path := "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h&panels=context"
	body := request(t, h, "GET", path, false, 200)
	if strings.Count(body, `"reason":"api_missing"`) != 2 || strings.Contains(body, `"series"`) {
		t.Fatalf("expected unavailable with api_missing for both supported parts: %s", body)
	}
}

func awaitChartPanels(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		body := request(t, h, "GET", path, false, 200)
		if !strings.Contains(body, `"pending":true`) {
			return body
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("context batch did not finish")
	return ""
}

func TestChartPanelsDelayedKRCloseAndTransientRetry(t *testing.T) {
	u := newChartUpstream(t)
	u.daily = "[" + chartBarJSON(time.Date(2026, 11, 19, 0, 0, 0, 0, kst), "100", "105", "95", "101", "") + "]"
	original := u.Override
	u.Override = func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/trading/api/retro/v1/session_observation":
			fake.WriteJSON(w, http.StatusOK, []byte(`{"data":[{"symbol":"005930","market":"kr","venue":"KRX","session":"KRX_REGULAR","phase":"ended","session_end":"2026-11-19T16:30:00+09:00"}]}`))
		case "/trading/api/research-minutes/market-context":
			if got := r.URL.Query().Get("as_of"); got != "2026-11-19T07:30:00Z" {
				t.Errorf("queried %s instead of delayed calendar close", got)
			}
			_ = json.NewEncoder(w).Encode(at.MarketContext{
				Market: "kr", SymbolInvestorFlow: at.MarketContextPart{Status: "not_available", Reason: "rate_limited"},
			})
		default:
			original(w, r)
		}
	}
	client, err := at.NewMinuteRequests(u.URL, chartToken)
	if err != nil {
		t.Fatal(err)
	}
	h := chartHandler(t, u, WithPriceMinutes(client, nil, nil))
	nowFunc = func() time.Time { return time.Date(2026, 11, 20, 12, 0, 0, 0, kst) }
	body := awaitChartPanels(t, h, "/symbol/chart/data?market=kr&symbol=005930&tf=1d&panels=context")
	if !strings.Contains(body, `"retry":true`) || !strings.Contains(body, `"reason":"rate_limited"`) {
		t.Fatalf("retry must cover a transient AT part response: %s", body)
	}
}

func TestChartPanelsKeyChangesWhenHistoricalBarArrives(t *testing.T) {
	u := newChartUpstream(t)
	h := chartHandler(t, u)
	const path = "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h"
	read := func() struct {
		Last int64  `json:"last_t"`
		Key  string `json:"panel_key"`
	} {
		var response struct {
			Data struct {
				Last int64  `json:"last_t"`
				Key  string `json:"panel_key"`
			}
		}
		body := request(t, h, "GET", path, false, 200)
		if err := json.Unmarshal([]byte(body), &response); err != nil {
			t.Fatal(err)
		}
		return response.Data
	}
	first := read()
	at := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	u.bars = strings.TrimSuffix(chartBars("1h"), "]") + "," + chartBarJSON(at, "65000000", "65300000", "64900000", "65200000", "") + "]"
	// The chart's bar reads are shared for chartReadTTL (hk 8880): the arrival is seen after it.
	base := nowFunc()
	nowFunc = func() time.Time { return base.Add(chartReadTTL + time.Second) }
	new := read()
	if first.Last != new.Last || first.Key == new.Key {
		t.Fatalf("historical slot must change the context key with the same last bar: %v -> %v", first, new)
	}
}

func TestChartVolumeUsesTwentyCompletedObservations(t *testing.T) {
	bars := quietBars(25)
	regular, spike, below, large := 9.0, 19.0, 20.0, 1000.0
	for i := range bars {
		bars[i].Volume = &regular
	}
	bars[1].Partial, bars[1].Volume = true, &large
	bars[2].Known, bars[2].Volume = false, &large
	bars[3].Volume = nil
	bars[22].Volume = &spike
	bars[23].Volume = &below
	bars[24].Volume = &large
	// The actual close is later than the nominal one-hour step.
	bars[24].End = bars[24].At.Add(2 * time.Hour)
	v := &chartView{Market: "upbit"}
	buildChartData(v, chartInput{bars: bars, step: time.Hour, tf: "1h", now: bars[24].At.Add(time.Hour)})

	raw, avg := v.Data.Panes[0].Series[0].Points, v.Data.Panes[0].Series[1].Points
	for i := 0; i < 22; i++ {
		if avg[i].Value != nil || raw[i].Badge != "" {
			t.Fatalf("slot %d has an average before 20 completed observations", i)
		}
	}
	if avg[22].Value == nil || *avg[22].Value != 9.5 || raw[22].Badge != "평균 대비 2.00배" {
		t.Fatalf("exactly twice the average must be marked: %+v / %+v", avg[22], raw[22])
	}
	if avg[23].Value == nil || *avg[23].Value != 10.05 || raw[23].Badge != "" {
		t.Fatalf("the next average must evict the oldest observation and skip a below-threshold bar: %+v / %+v", avg[23], raw[23])
	}
	if avg[24].Value != nil || !raw[24].Forming || raw[24].Value != &large || raw[24].Badge != "" {
		t.Fatalf("forming volume must remain visible and excluded: %+v / %+v", avg[24], raw[24])
	}
	if raw[2].Value != nil || raw[3].Value != nil || v.Data.Bars[2].S != "unknown" {
		t.Fatalf("missing observations must stay blank: %+v / %+v", raw[2], raw[3])
	}
}

func TestChartVolumeExactTwiceAverageBoundary(t *testing.T) {
	bars := quietBars(20)
	for i := range bars {
		raw := "0.09"
		if i == 19 {
			raw = "0.19"
		}
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			t.Fatal(err)
		}
		bars[i].Volume, bars[i].VolumeS = &value, raw
	}
	v := &chartView{Market: "upbit"}
	buildChartData(v, chartInput{bars: bars, step: time.Hour, tf: "1h", now: bars[len(bars)-1].End})
	raw, avg := v.Data.Panes[0].Series[0].Points, v.Data.Panes[0].Series[1].Points
	if avg[19].Value == nil || raw[19].Badge != "평균 대비 2.00배" {
		t.Fatalf("exact twice average must be marked: %+v / %+v", avg[19], raw[19])
	}
	if raw[18].Badge != "" {
		t.Fatalf("a bar below twice the average must stay unmarked: %+v", raw[18])
	}
}

func TestChartSwingConfirmationUsesTheClosingBar(t *testing.T) {
	bars := quietBars(7)
	pivots := []at.PivotRow{
		testPivot("high", "110", 0, 3),
		testPivot("low", "100", 2, 7),
		testPivot("high", "115", 5, 8),
	}
	pivots[2].Provisional, pivots[2].ConfirmedAt = true, nil
	v := &chartView{Market: "upbit"}
	buildChartData(v, chartInput{bars: bars, pivots: pivots, step: time.Hour, tf: "1h", now: bars[6].End})
	for i, slot := range []int{2, 6} {
		p := v.Data.Pivots[i]
		if p.ConfirmT == nil || *p.ConfirmT != bars[slot].At.Unix() || *p.ConfirmT == p.T {
			t.Fatalf("swing %d must mark the bar that closed at confirmation: %+v", i, p)
		}
	}
	p := v.Data.Pivots[2]
	if p.ConfirmT != nil || !strings.Contains(p.Label, "미확정") {
		t.Fatalf("provisional swing must have only its provisional label: %+v", p)
	}
}
