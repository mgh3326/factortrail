package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type panePoint struct {
	Time  int64    `json:"time"`
	Value *float64 `json:"value,omitempty"`
	Badge string   `json:"badge,omitempty"`
}

type paneSeries struct {
	Name   string      `json:"name"`
	Points []panePoint `json:"points"`
}

type paneStatus struct {
	Time   int64  `json:"time"`
	Part   string `json:"part"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

type chartPane struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Source       string       `json:"source"`
	Note         string       `json:"note,omitempty"`
	HiddenReason string       `json:"hidden_reason,omitempty"`
	LastReceived *time.Time   `json:"last_received,omitempty"`
	Series       []paneSeries `json:"series,omitempty"`
	Statuses     []paneStatus `json:"statuses,omitempty"`
}

func (p *chartPane) add(name string, point panePoint, received time.Time) {
	if point.Value != nil && !received.IsZero() && (p.LastReceived == nil || received.After(*p.LastReceived)) {
		p.LastReceived = &received
	}
	for i := range p.Series {
		if p.Series[i].Name == name {
			p.Series[i].Points = append(p.Series[i].Points, point)
			return
		}
	}
	p.Series = append(p.Series, paneSeries{Name: name, Points: []panePoint{point}})
}

func contextPanes(market string) []chartPane {
	panes := []chartPane{
		{ID: "funding", Name: "펀딩 요율 (%)", Source: "Binance USD-M · crypto_insight_snapshots"},
		{ID: "oi", Name: "미결제약정", Source: "Binance USD-M · crypto_insight_snapshots"},
		{ID: "investors", Name: "종목 수급 (주)", Source: "investor_flow_snapshots"},
		{ID: "market-flow", Name: "시장 수급 (원)", Source: "kr_market_investor_net", Note: "장중 수급 미제공(AT 계약 없음)"},
		{ID: "program", Name: "프로그램 순매수 (원)", Source: "kr_program_trading_observations"},
	}
	for i := range panes {
		if i < 2 && !cryptoMarket(market) {
			panes[i].HiddenReason = "암호화폐 차트에서 제공"
		}
		if i >= 2 && market != "kr" {
			panes[i].HiddenReason = "국내 주식 차트에서 제공"
		}
	}
	return panes
}

func paneNumber(raw any) *float64 {
	var n float64
	var err error
	switch v := raw.(type) {
	case *string:
		if v == nil {
			return nil
		}
		return paneNumber(*v)
	case string:
		n, err = strconv.ParseFloat(v, 64)
	case json.Number:
		n, err = v.Float64()
	case float64:
		n = v
	default:
		return nil
	}
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return nil
	}
	return &n
}

func panelBarClose(market, tf string, start, end time.Time, step time.Duration) time.Time {
	if !end.IsZero() {
		return end
	}
	if market == "kr" && tf == "1d" {
		y, m, d := start.In(kst).Date()
		return time.Date(y, m, d, 15, 30, 0, 0, kst)
	}
	return start.Add(step)
}

type chartContextReader interface {
	MarketContext(context.Context, string, string, time.Time) (autotrader.MarketContext, error)
}

func (s server) loadChartContext(ctx context.Context, data *chartData, now time.Time) {
	var reader chartContextReader
	if s.latestMinutes != nil {
		reader = s.latestMinutes
	}
	fillChartContext(ctx, reader, data, now)
}

type contextRead struct {
	value autotrader.MarketContext
	err   error
}

func fillChartContext(ctx context.Context, reader chartContextReader, data *chartData, now time.Time) {
	market := retroMarket(data.Market)
	if market != "crypto" && market != "kr" {
		return
	}
	var indices []int
	for i, close := range data.panelCloses {
		if !close.IsZero() && !close.After(now) {
			indices = append(indices, i)
		}
	}
	if reader == nil {
		markPanelUnavailable(data, "api_missing")
		return
	}
	if len(indices) == 0 {
		return
	}
	results := make([]contextRead, len(data.Bars))
	read := func(i int) contextRead {
		value, err := reader.MarketContext(ctx, market, data.Symbol, data.panelCloses[i])
		return contextRead{value: value, err: err}
	}
	// The newest close also checks whether the route is deployed, before
	// asking AT to resolve the historical window.
	last := indices[len(indices)-1]
	results[last] = read(last)
	if apiMissing(results[last].err) {
		markPanelUnavailable(data, "api_missing")
		return
	}
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(4, len(indices)-1) {
		workers.Go(func() {
			for i := range jobs {
				results[i].err = ctx.Err()
				if results[i].err == nil {
					results[i] = read(i)
				}
			}
		})
	}
	for _, i := range indices[:len(indices)-1] {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	for _, i := range indices {
		at, cutoff := data.Bars[i].T, data.panelCloses[i]
		result := results[i]
		if result.err != nil {
			reason := "read_failed"
			if apiMissing(result.err) {
				reason = "api_missing"
			}
			for j := range data.Panes {
				if p := &data.Panes[j]; p.ID != "volume" && p.HiddenReason == "" {
					p.Statuses = append(p.Statuses, paneStatus{Time: at, Part: p.ID, Status: "unavailable", Reason: reason})
				}
			}
			continue
		}
		data.addContext(at, cutoff, result.value)
	}
}

func apiMissing(err error) bool {
	var call *autotrader.CallError
	return errors.As(err, &call) && (call.Status == http.StatusNotFound || call.Code == autotrader.ErrorCodeFeatureOff)
}

func markPanelUnavailable(data *chartData, reason string) {
	for i := range data.Panes {
		p := &data.Panes[i]
		if p.ID != "volume" && p.HiddenReason == "" {
			p.Statuses = append(p.Statuses, paneStatus{Part: p.ID, Status: "unavailable", Reason: reason})
		}
	}
}

func (d *chartData) addContext(at int64, cutoff time.Time, value autotrader.MarketContext) {
	switch retroMarket(d.Market) {
	case "crypto":
		funding, oi := &d.Panes[1], &d.Panes[2]
		funding.addMetric(at, cutoff, value.FundingRate, "funding_rate", 100)
		oi.addMetric(at, cutoff, value.OpenInterest, "open_interest", 1)
	case "kr":
		symbol, market, program := &d.Panes[3], &d.Panes[4], &d.Panes[5]
		symbolRows := symbol.rows(at, cutoff, value.SymbolInvestorFlow, "symbol_investor_flow", true)
		marketRows := market.rows(at, cutoff, value.MarketInvestorFlow, "market_investor_flow", true)
		if len(symbolRows) != 0 {
			row := symbolRows[0]
			symbol.addField("외국인", "foreign_net", at, row)
			symbol.addField("기관", "institution_net", at, row)
		} else {
			for _, row := range latestPaneRows(marketRows, "market") {
				market.addMarketFlow(at, row)
			}
		}
		programRows := program.rows(at, cutoff, value.ProgramTrading, "program_trading", false)
		for _, row := range latestPaneRows(programRows, "market", "venue") {
			program.addField(fmt.Sprint(row.item["market"], " ", row.item["venue"]), "total_net_amount", at, row)
		}
	}
}

func (p *chartPane) addMetric(at int64, cutoff time.Time, part autotrader.MarketContextPart, field string, scale float64) {
	for _, row := range p.rows(at, cutoff, part, field, false) {
		if n := paneNumber(row.item[field]); n != nil {
			*n *= scale
			if !math.IsInf(*n, 0) {
				p.add(p.Name, panePoint{Time: at, Value: n}, row.received)
				return
			}
		}
	}
}

type paneObservation struct {
	item     map[string]any
	received time.Time
}

func paneTime(value any) time.Time {
	s, _ := value.(string)
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// rows preserves API status even when no values can be drawn at this close.
// The API returns newest events first and resolves revisions per key.
func (p *chartPane) rows(at int64, cutoff time.Time, part autotrader.MarketContextPart, name string, sameSession bool) []paneObservation {
	p.Statuses = append(p.Statuses, paneStatus{Time: at, Part: name, Status: part.Status, Reason: part.Reason})
	if part.Backfilled || part.Status != "ok" && part.Status != "fetched" {
		return nil
	}
	var rows []paneObservation
	for _, item := range part.Items {
		event, known := paneTime(item["event_time"]), paneTime(item["known_at"])
		if item["backfilled"] == true || event.IsZero() || known.IsZero() || event.After(cutoff) || known.After(cutoff) {
			continue
		}
		if sameSession && event.In(kst).Format(time.DateOnly) != cutoff.In(kst).Format(time.DateOnly) {
			continue
		}
		rows = append(rows, paneObservation{item: item, received: known})
	}
	return rows
}

// AT orders results newest-first. Keep each market/venue independently,
// so a newer revision cannot overwrite another venue in the series.
func latestPaneRows(rows []paneObservation, keys ...string) []paneObservation {
	seen := make(map[string]bool)
	var latest []paneObservation
	for _, row := range rows {
		var key string
		for _, field := range keys {
			key += fmt.Sprint(row.item[field]) + "/"
		}
		if !seen[key] {
			seen[key] = true
			latest = append(latest, row)
		}
	}
	return latest
}

func paneBadge(basis any) string {
	switch basis {
	case "tentative", "provisional":
		return "잠정"
	case "confirmed":
		return "확정"
	}
	return ""
}

func (p *chartPane) addField(name, field string, at int64, row paneObservation) {
	if n := paneNumber(row.item[field]); n != nil {
		p.add(name, panePoint{Time: at, Value: n, Badge: paneBadge(row.item["basis"])}, row.received)
	}
}

func (p *chartPane) addMarketFlow(at int64, row paneObservation) {
	groups, _ := row.item["groups"].([]any)
	market, _ := row.item["market"].(string)
	var institution float64
	var institutionCount int
	basis := "confirmed"
	for _, raw := range groups {
		group, _ := raw.(map[string]any)
		switch group["investor_code"] {
		case "9000":
			p.addField(market+" 외국인", "net_amount", at, paneObservation{item: group, received: paneTime(group["first_received_at"])})
		case "1000", "2000", "3000", "3100", "4000", "5000", "6000":
			if n := paneNumber(group["net_amount"]); n != nil {
				institution += *n
				institutionCount++
				if group["basis"] != "confirmed" {
					basis = "tentative"
				}
			}
		}
	}
	if institutionCount > 0 && !math.IsInf(institution, 0) {
		p.add(market+" 기관 합산", panePoint{Time: at, Value: &institution, Badge: paneBadge(basis)}, row.received)
	}
}
