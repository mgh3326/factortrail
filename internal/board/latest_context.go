package board

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const latestContextFreshness = 5 * time.Minute

type LatestContextReader interface {
	LatestContext(context.Context, string, string) (autotrader.LatestResearchContext, error)
}

type contextPartView struct {
	Name, Status, Label                               string
	Source, Market, Session, BasisTime, FirstReceived string
	Items                                             []contextItemView
}

type contextItemView struct {
	Source, Market, Session, BasisTime, FirstReceived string
	Summary, Detail                                   string
	Restored                                          bool
}

type latestContextView struct {
	Market, Symbol, ReadURL, RefreshURL string
	Parts                               []contextPartView
	ShouldRead                          bool
	Supported                           bool
}

type contextSnapshot struct {
	context  autotrader.LatestResearchContext
	received time.Time
	stale    bool
}

type contextFlight struct {
	done     chan struct{}
	snapshot *contextSnapshot
	err      error
}

type latestContextCache struct {
	mu      sync.Mutex
	reader  LatestContextReader
	values  map[string]contextSnapshot
	flights map[string]*contextFlight
	now     func() time.Time
}

func newLatestContextCache(reader LatestContextReader) *latestContextCache {
	return &latestContextCache{reader: reader, values: make(map[string]contextSnapshot), flights: make(map[string]*contextFlight), now: nowFunc}
}

func WithLatestContext(reader LatestContextReader) Option {
	return func(s *server) {
		s.contextReader = reader
		s.contextCache = newLatestContextCache(reader)
	}
}

func contextKey(market, symbol string) string { return market + "/" + strings.ToUpper(symbol) }

func (c *latestContextCache) cached(market, symbol string) (contextSnapshot, bool, bool) {
	if c == nil {
		return contextSnapshot{}, false, true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.values[contextKey(market, symbol)]
	return value, ok, !ok || value.stale || c.now().Sub(value.received) >= latestContextFreshness
}

func (c *latestContextCache) read(market, symbol string, force bool) (contextSnapshot, error) {
	key := contextKey(market, symbol)
	c.mu.Lock()
	if value, ok := c.values[key]; ok && !force && !value.stale && c.now().Sub(value.received) < latestContextFreshness {
		c.mu.Unlock()
		return value, nil
	}
	if flight := c.flights[key]; flight != nil {
		c.mu.Unlock()
		<-flight.done
		return flight.snapshotValue(), flight.err
	}
	flight := &contextFlight{done: make(chan struct{})}
	c.flights[key] = flight
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	data, err := c.reader.LatestContext(ctx, market, symbol)
	cancel()
	c.mu.Lock()
	if err == nil {
		value := contextSnapshot{context: data, received: c.now()}
		c.values[key] = value
		flight.snapshot = &value
	} else if previous, ok := c.values[key]; ok {
		previous.stale = true
		c.values[key] = previous
		flight.snapshot = &previous
	}
	flight.err = err
	delete(c.flights, key)
	close(flight.done)
	c.mu.Unlock()
	return flight.snapshotValue(), err
}

func (f *contextFlight) snapshotValue() contextSnapshot {
	if f.snapshot == nil {
		return contextSnapshot{}
	}
	return *f.snapshot
}

func (s server) latestContextFor(market, symbol string, cutoff time.Time) latestContextView {
	view := latestContextView{Market: market, Symbol: symbol, ReadURL: contextURLWithCutoff(market, symbol, false, cutoff), RefreshURL: contextURLWithCutoff(market, symbol, true, cutoff), Supported: s.contextReader != nil && (market == "kr" || market == "us")}
	if !view.Supported {
		view.Parts = emptyContextParts(market, "unsupported")
		return view
	}
	value, exists, stale := s.contextCache.cached(market, symbol)
	view.ShouldRead = !exists || stale
	if !exists {
		view.Parts = emptyContextParts(market, "not_confirmed")
		return view
	}
	view.Parts = contextParts(value, cutoff, stale)
	return view
}

func emptyContextParts(market, status string) []contextPartView {
	parts := make([]contextPartView, 0, 4)
	for _, name := range []string{"뉴스", "공시", "일정", "종목 투자자 수급"} {
		parts = append(parts, contextPartView{
			Name: name, Status: status, Label: contextStatusLabel(status), Source: "AT latest-context",
			Market: market, Session: "해당 없음", BasisTime: "미확인", FirstReceived: "미확인",
		})
	}
	return parts
}

func contextParts(snapshot contextSnapshot, cutoff time.Time, stale bool) []contextPartView {
	data := snapshot.context
	parts := []struct {
		name string
		part autotrader.LatestContextPart
	}{
		{"뉴스", data.News}, {"공시", data.Disclosures}, {"일정", data.Calendar}, {"종목 투자자 수급", data.InvestorFlows},
	}
	out := make([]contextPartView, 0, len(parts))
	for _, part := range parts {
		status := part.part.Status
		if stale {
			status = "stale"
		}
		view := contextPartView{
			Name: part.name, Status: status, Label: contextStatusLabel(status), Source: "AT latest-context",
			Market: data.Market, Session: "해당 없음", BasisTime: timeLabel(data.ReadAt), FirstReceived: timeLabel(snapshot.received),
		}
		for _, item := range part.part.Items {
			kind := strings.ToLower(firstString(item, "kind"))
			if part.name == "종목 투자자 수급" && (strings.EqualFold(stringValue(item["scope"]), "market") || kind == "daily_investor_group" || kind == "latest_intraday_snapshot") {
				continue
			}
			basis := firstTime(item, "basis_time", "event_at", "event_time", "published_at", "provider_at", "as_of")
			received := firstTime(item, "first_received_at", "received_at", "first_observed_at")
			if received.IsZero() {
				received = snapshot.received
			}
			source := firstString(item, "source", "source_group", "kind")
			if source == "" {
				source = "AT latest-context"
			}
			session := firstString(item, "session", "session_segment", "venue")
			detail := ""
			if raw, err := json.Marshal(item["data"]); err == nil && string(raw) != "null" {
				detail = string(raw)
				if len(detail) > 500 {
					detail = detail[:500] + "…"
				}
			}
			view.Items = append(view.Items, contextItemView{
				Source: source, Market: data.Market, Session: fallback(session, "해당 없음"),
				BasisTime: timeLabel(basis), FirstReceived: timeLabel(received),
				Summary: firstString(item, "title", "name", "summary", "category", "market_group", "kind"),
				Detail:  detail, Restored: !cutoff.IsZero() && received.After(cutoff),
			})
		}
		if part.name == "종목 투자자 수급" && len(view.Items) == 0 && view.Status == "ok" {
			view.Status = "confirmed_none"
			view.Label = contextStatusLabel(view.Status)
		}
		out = append(out, view)
	}
	return out
}

func contextURL(market, symbol string, refresh bool) string {
	return contextURLWithCutoff(market, symbol, refresh, time.Time{})
}

func contextURLWithCutoff(market, symbol string, refresh bool, cutoff time.Time) string {
	query := url.Values{"market": {market}, "symbol": {symbol}}
	if refresh {
		query.Set("refresh", "true")
	}
	if !cutoff.IsZero() {
		query.Set("cutoff", cutoff.UTC().Format(time.RFC3339Nano))
	}
	return "/symbol/context?" + query.Encode()
}

func contextStatusLabel(status string) string {
	switch status {
	case "ok":
		return "조회 완료"
	case "confirmed_none":
		return "조회 완료, 자료 없음"
	case "stale":
		return "마지막 저장값"
	case "unsupported":
		return "미지원"
	default:
		return "조회 실패·미확인"
	}
}

func firstString(values map[string]any, keys ...string) string {
	for _, key := range keys {
		if value := strings.TrimSpace(stringValue(values[key])); value != "" {
			return value
		}
	}
	return ""
}

func stringValue(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case fmt.Stringer:
		return typed.String()
	default:
		return ""
	}
}

func firstTime(values map[string]any, keys ...string) time.Time {
	for _, key := range keys {
		if value := stringValue(values[key]); value != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
				return parsed
			}
		}
	}
	return time.Time{}
}

func timeLabel(value time.Time) string {
	if value.IsZero() {
		return "미확인"
	}
	return value.In(kst).Format("2006-01-02 15:04:05 MST")
}

func fallback(value, otherwise string) string {
	if value == "" {
		return otherwise
	}
	return value
}

func (s server) latestSymbolContext(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	selected, ok := parseSelection(query)
	symbol := query.Get("symbol")
	if !sameOrigin(r) || err != nil || !ok || query.Get("market") == "" || !autotrader.ValidSymbol(symbol) {
		http.NotFound(w, r)
		return
	}
	cutoff := time.Time{}
	if rawCutoff := query.Get("cutoff"); rawCutoff != "" {
		cutoff, _ = time.Parse(time.RFC3339Nano, rawCutoff)
	}
	view := latestContextView{Market: selected.Market, Symbol: symbol, ReadURL: contextURLWithCutoff(selected.Market, symbol, false, cutoff), RefreshURL: contextURLWithCutoff(selected.Market, symbol, true, cutoff)}
	if s.contextReader == nil || (selected.Market != "kr" && selected.Market != "us") {
		view = s.latestContextFor(selected.Market, symbol, time.Time{})
	} else {
		snapshot, readErr := s.contextCache.read(selected.Market, symbol, query.Get("refresh") == "true")
		view = latestContextView{Market: selected.Market, Symbol: symbol, ReadURL: contextURLWithCutoff(selected.Market, symbol, false, cutoff), RefreshURL: contextURLWithCutoff(selected.Market, symbol, true, cutoff), Supported: true}
		if snapshot.received.IsZero() {
			view.Parts = emptyContextParts(selected.Market, "not_confirmed")
		} else {
			view.Parts = contextParts(snapshot, cutoff, readErr != nil || snapshot.stale)
		}
	}
	s.render(w, r, "research-context", view, http.StatusOK)
}
