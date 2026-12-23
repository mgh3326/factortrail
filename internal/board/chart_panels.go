package board

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type panePoint struct {
	Time    int64    `json:"time"`
	Value   *float64 `json:"value,omitempty"`
	Badge   string   `json:"badge,omitempty"`
	Forming bool     `json:"forming,omitempty"`
}

type paneLive struct {
	Value    float64   `json:"value"`
	Received time.Time `json:"received"`
	Observed time.Time `json:"observed"`
	Stale    bool      `json:"stale"`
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
	Live         *paneLive    `json:"live,omitempty"`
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
	if cryptoMarket(market) {
		return panes[:2]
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

func volumeDecimal(b chartBar) (*big.Rat, bool) {
	text := b.VolumeS
	if text == "" && b.Volume != nil {
		text = strconv.FormatFloat(*b.Volume, 'f', -1, 64)
	}
	if text == "" {
		return nil, false
	}
	value, ok := new(big.Rat).SetString(text)
	return value, ok
}

func panelBarClose(start, end time.Time, step time.Duration) time.Time {
	if !end.IsZero() {
		return end
	}
	return start.Add(step)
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
		programRows := program.rows(at, cutoff, value.ProgramTrading, "program_trading", true)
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

const (
	BinanceFundingMaxAge      = 9 * time.Hour
	BinanceOpenInterestMaxAge = 15 * time.Minute
)

// BinancePositioningPoint is a stored USD-M observation aligned to a candle.
type BinancePositioningPoint struct {
	BarTime         int64
	Metric, Value   string
	Event, Received time.Time
}

type BinancePositioningSource interface {
	BinancePositioning(context.Context, string, []time.Time, []time.Time) ([]BinancePositioningPoint, error)
}

func WithBinancePositioning(source BinancePositioningSource) Option {
	return func(s *server) { s.binancePositioning = source }
}

func (s server) loadBinancePositioning(ctx context.Context, data *chartData, now time.Time) chartContextResponse {
	response := chartContextResponse{Panes: data.Panes[1:]}
	if len(data.panelSlots) == 0 {
		return response
	}

	opens := make([]time.Time, len(data.panelSlots)+1)
	cutoffs := make([]time.Time, len(data.panelSlots)+1)
	for i, slot := range data.panelSlots {
		opens[i], cutoffs[i] = time.Unix(slot.at, 0).UTC(), slot.close
	}
	// A separate cutoff supplies the live reading without changing any candle.
	opens[len(opens)-1], cutoffs[len(cutoffs)-1] = time.Unix(0, 0).UTC(), now
	points, err := s.binancePositioning.BinancePositioning(ctx, data.Symbol, opens, cutoffs)
	if err != nil {
		markPanelUnavailable(data, "read_failed")
		response.Retry = true
		return response
	}
	var freshFunding, freshOI bool
	for _, point := range points {
		n := paneNumber(point.Value)
		if n == nil {
			continue
		}
		var pane *chartPane
		var maxAge time.Duration
		switch point.Metric {
		case "funding_settlement_rate", "funding_rate":
			pane = &data.Panes[1]
			maxAge = BinanceFundingMaxAge
			*n *= 100
		case "open_interest":
			pane = &data.Panes[2]
			maxAge = BinanceOpenInterestMaxAge
		default:
			continue
		}
		if point.BarTime == 0 {
			stale := now.Sub(point.Event) > maxAge
			pane.Live = &paneLive{Value: *n, Received: point.Received, Observed: point.Event, Stale: stale}
			if point.Metric == "funding_settlement_rate" {
				freshFunding = !stale
			}
			if point.Metric == "open_interest" {
				freshOI = !stale
			}
			continue
		}
		pane.add(pane.Name, panePoint{Time: point.BarTime, Value: n}, point.Received)
	}
	// Refresh independently of candle changes, since receipts can arrive between closes.
	if s.latestMinutes != nil && (!freshFunding || !freshOI) {
		response.Pending = s.chartContexts.refreshBinance(ctx, s.latestMinutes, data.Symbol, now)
	}
	response.Retry = true
	return response
}
