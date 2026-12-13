package board

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestChartPanelsPointInTime(t *testing.T) {
	upstream := newChartUpstream(t)
	bars := upstream.Override
	upstream.Override = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/trading/api/research-minutes/market-context" {
			bars(w, r)
			return
		}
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
	body = request(t, h, "GET", path+"&panels=context", false, 200)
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
	if got := panelBarClose("kr", "1h", start, close, time.Hour); !got.Equal(close) {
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
