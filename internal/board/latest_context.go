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

	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const latestContextFreshness = 5 * time.Minute
const latestContextRetention = 15 * time.Minute
const latestContextMaxEntries = 256
const latestContextRequestTimeout = autotrader.LatestContextTimeout + 2*time.Second

type LatestContextReader interface {
	LatestContext(context.Context, string, string) (autotrader.LatestResearchContext, error)
}

type contextPartView struct {
	Name, Status, Label                               string
	Source, Market, Session, BasisTime, FirstReceived string
	ReadAt                                            string
	Items                                             []contextItemView
}

type contextItemView struct {
	Source, Market, Session, BasisTime, FirstReceived string
	Summary, Detail                                   string
	Restored                                          bool
	// At is the item's own time, zero when it has none; BasisTime may be the
	// part's. DateOnly marks a time recorded as a calendar day.
	At       time.Time
	DateOnly bool
}

type latestContextView struct {
	Market, Symbol, ReadURL, RefreshURL string
	Parts                               []contextPartView
	ShouldRead                          bool
	Supported                           bool
	// SectionOOB and ButtonOOB mark what a scoring fragment replaces out of band.
	SectionOOB, ButtonOOB bool
	// AwaitBaseline holds the refresh button until the first screen has sent
	// its baseline.
	AwaitBaseline bool
}

type contextSnapshot struct {
	context      autotrader.LatestResearchContext
	attemptedAt  time.Time
	lastUsed     time.Time
	partReceived map[string]time.Time
}

func (s contextSnapshot) observeCache(ctx context.Context) {
	for _, at := range s.partReceived {
		observe.CacheUsed(ctx, at)
	}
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
	max     int
	retain  time.Duration
}

func newLatestContextCache(reader LatestContextReader) *latestContextCache {
	return &latestContextCache{reader: reader, values: make(map[string]contextSnapshot), flights: make(map[string]*contextFlight), now: nowFunc, max: latestContextMaxEntries, retain: latestContextRetention}
}

func WithLatestContext(reader LatestContextReader) Option {
	return func(s *server) {
		s.contextReader = reader
		s.contextCache = newLatestContextCache(reader)
	}
}

func contextKey(market, symbol string) string {
	return market + "/" + autotrader.NormalizeResearchSymbol(market, symbol)
}

func (c *latestContextCache) cached(market, symbol string) (contextSnapshot, bool, bool) {
	if c == nil {
		return contextSnapshot{}, false, true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.evict(now)
	value, ok := c.values[contextKey(market, symbol)]
	if ok {
		value.lastUsed = now
		c.values[contextKey(market, symbol)] = value
	}
	return cloneContextSnapshot(value), ok, !ok || now.Sub(value.attemptedAt) >= latestContextFreshness
}

func (c *latestContextCache) read(ctx context.Context, market, symbol string, force bool) (contextSnapshot, error) {
	symbol = autotrader.NormalizeResearchSymbol(market, symbol)
	key := contextKey(market, symbol)
	c.mu.Lock()
	now := c.now()
	c.evict(now)
	if value, ok := c.values[key]; ok && !force && now.Sub(value.attemptedAt) < latestContextFreshness {
		value.lastUsed = now
		c.values[key] = value
		snapshot := cloneContextSnapshot(value)
		c.mu.Unlock()
		snapshot.observeCache(ctx)
		return snapshot, nil
	}
	if flight := c.flights[key]; flight != nil {
		c.mu.Unlock()
		stop := observe.ATWait(ctx)
		defer stop()
		select {
		case <-flight.done:
			return flight.snapshotValue(), flight.err
		case <-ctx.Done():
			return contextSnapshot{}, ctx.Err()
		}
	}
	flight := &contextFlight{done: make(chan struct{})}
	c.flights[key] = flight
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), latestContextRequestTimeout)
	data, err := c.reader.LatestContext(ctx, market, symbol)
	cancel()
	c.mu.Lock()
	now = c.now()
	previous, exists := c.values[key]
	value := mergeContextSnapshot(previous, exists, data, market, symbol, now, err)
	c.values[key] = value
	snapshot := cloneContextSnapshot(value)
	flight.snapshot = &snapshot
	c.evict(now)
	flight.err = err
	delete(c.flights, key)
	close(flight.done)
	c.mu.Unlock()
	return flight.snapshotValue(), err
}

func cloneContextSnapshot(value contextSnapshot) contextSnapshot {
	if value.partReceived != nil {
		received := make(map[string]time.Time, len(value.partReceived))
		for name, at := range value.partReceived {
			received[name] = at
		}
		value.partReceived = received
	}
	return value
}

func (c *latestContextCache) evict(now time.Time) {
	for key, value := range c.values {
		if !value.lastUsed.IsZero() && now.Sub(value.lastUsed) >= c.retain {
			delete(c.values, key)
		}
	}
	for len(c.values) > c.max {
		oldestKey := ""
		var oldest time.Time
		for key, value := range c.values {
			if oldestKey == "" || value.lastUsed.Before(oldest) {
				oldestKey, oldest = key, value.lastUsed
			}
		}
		delete(c.values, oldestKey)
	}
}

func mergeContextSnapshot(previous contextSnapshot, exists bool, incoming autotrader.LatestResearchContext, market, symbol string, now time.Time, readErr error) contextSnapshot {
	if !exists {
		previous = contextSnapshot{
			context:      autotrader.LatestResearchContext{Market: market, Symbol: symbol},
			partReceived: make(map[string]time.Time),
		}
	}
	if previous.partReceived == nil {
		previous.partReceived = make(map[string]time.Time)
	}
	previous.attemptedAt = now
	previous.lastUsed = now
	if readErr == nil {
		incoming.Symbol = autotrader.NormalizeResearchSymbol(market, incoming.Symbol)
		incoming.InvestorFlows = symbolScopedFlows(incoming.InvestorFlows)
		mergePart := func(name string, old *autotrader.LatestContextPart, next autotrader.LatestContextPart) {
			if next.Status == "not_confirmed" {
				if usableContextPart(*old) {
					old.Status = "stale"
					return
				}
				*old = next
				return
			}
			if next.Status == "unsupported" && usableContextPart(*old) {
				old.Status = "stale"
				return
			}
			if next.Status == "stale" && !usableContextPart(next) {
				if usableContextPart(*old) {
					old.Status = "stale"
					return
				}
				next.Status = "not_confirmed"
			}
			if next.Status != "ok" && next.Status != "confirmed_none" && next.Status != "unsupported" && next.Status != "stale" {
				if usableContextPart(*old) {
					old.Status = "stale"
					return
				}
				*old = next
				return
			}
			*old = next
			if next.Status == "ok" || next.Status == "confirmed_none" || next.Status == "unsupported" || (next.Status == "stale" && usableContextPart(next)) {
				previous.partReceived[name] = now
			}
		}
		mergePart("news", &previous.context.News, incoming.News)
		mergePart("disclosures", &previous.context.Disclosures, incoming.Disclosures)
		mergePart("calendar_events", &previous.context.Calendar, incoming.Calendar)
		mergePart("investor_flows", &previous.context.InvestorFlows, incoming.InvestorFlows)
		previous.context.Market = market
		previous.context.Symbol = symbol
		previous.context.ReadAt = incoming.ReadAt
		previous.context.ProviderCalls = incoming.ProviderCalls
		return previous
	}
	for _, name := range []string{"news", "disclosures", "calendar_events", "investor_flows"} {
		part := contextPartByName(previous.context, name)
		if usableContextPart(part) {
			part.Status = "stale"
		} else if part.Status != "unsupported" {
			part.Status = "not_confirmed"
		}
		setContextPart(&previous.context, name, part)
	}
	return previous
}

func contextPartByName(data autotrader.LatestResearchContext, name string) autotrader.LatestContextPart {
	switch name {
	case "news":
		return data.News
	case "disclosures":
		return data.Disclosures
	case "calendar_events":
		return data.Calendar
	default:
		return data.InvestorFlows
	}
}

func setContextPart(data *autotrader.LatestResearchContext, name string, part autotrader.LatestContextPart) {
	switch name {
	case "news":
		data.News = part
	case "disclosures":
		data.Disclosures = part
	case "calendar_events":
		data.Calendar = part
	default:
		data.InvestorFlows = part
	}
}

func usableContextPart(part autotrader.LatestContextPart) bool {
	return part.Status == "confirmed_none" || (part.Status == "stale" && (len(part.Items) > 0 || part.Source != nil || part.BasisTime != nil)) || (part.Status == "ok" && len(part.Items) > 0)
}

func symbolScopedFlows(part autotrader.LatestContextPart) autotrader.LatestContextPart {
	items := make([]map[string]any, 0, len(part.Items))
	for _, item := range part.Items {
		kind := strings.ToLower(firstString(item, "kind"))
		source := strings.ToLower(firstString(item, "source"))
		scope := strings.ToLower(firstString(item, "scope"))
		if kind == "daily_investor_group" || kind == "latest_intraday_snapshot" || scope == "market" || (scope != "" && scope != "symbol") || (scope == "" && source == "toss_investor_rankings") {
			continue
		}
		items = append(items, item)
	}
	part.Items = items
	if part.Status == "ok" && len(items) == 0 {
		part.Status = "confirmed_none"
	} else if part.Status == "stale" && len(items) == 0 {
		part.Status = "not_confirmed"
	}
	return part
}

func (f *contextFlight) snapshotValue() contextSnapshot {
	if f.snapshot == nil {
		return contextSnapshot{}
	}
	return cloneContextSnapshot(*f.snapshot)
}

func (s server) latestContextFor(ctx context.Context, market, symbol string, cutoff time.Time, retro bool) latestContextView {
	symbol = autotrader.NormalizeResearchSymbol(market, symbol)
	view := latestContextView{Market: market, Symbol: symbol, ReadURL: contextURLWithCutoff(market, symbol, false, cutoff, retro), RefreshURL: contextURLWithCutoff(market, symbol, true, cutoff, retro), Supported: s.contextReader != nil && (market == "kr" || market == "us")}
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
	value.observeCache(ctx)
	view.Parts = contextParts(value, cutoff, s.contextCache.now())
	return view
}

func emptyContextParts(market, status string) []contextPartView {
	parts := make([]contextPartView, 0, 4)
	for _, name := range []string{"뉴스", "공시", "일정", "종목 투자자 수급"} {
		parts = append(parts, contextPartView{
			Name: name, Status: status, Label: contextStatusLabel(status), Source: "AT latest-context",
			Market: market, Session: "해당 없음", BasisTime: "미확인", FirstReceived: "미확인", ReadAt: "미확인",
		})
	}
	return parts
}

func contextParts(snapshot contextSnapshot, cutoff, now time.Time) []contextPartView {
	data := snapshot.context
	parts := []struct {
		key, label string
		part       autotrader.LatestContextPart
	}{
		{"news", "뉴스", data.News}, {"disclosures", "공시", data.Disclosures}, {"calendar_events", "일정", data.Calendar}, {"investor_flows", "종목 투자자 수급", data.InvestorFlows},
	}
	out := make([]contextPartView, 0, len(parts))
	for _, part := range parts {
		status := part.part.Status
		partReceived := snapshot.partReceived[part.key]
		if usableContextPart(part.part) && !partReceived.IsZero() && now.Sub(partReceived) >= latestContextFreshness {
			status = "stale"
		}
		basis := parseContextTime(part.part.BasisTime)
		sourceLabel := contextValueLabel(part.part.Source)
		if sourceLabel == "" {
			sourceLabel = "AT latest-context"
		}
		view := contextPartView{
			Name: part.label, Status: status, Label: contextStatusLabel(status), Source: sourceLabel,
			Market: data.Market, Session: "해당 없음", BasisTime: timeLabel(basis), FirstReceived: timeLabel(partReceived), ReadAt: timeLabel(data.ReadAt),
		}
		for _, item := range part.part.Items {
			own, dateOnly := itemOwnTime(item)
			itemBasis := own
			if itemBasis.IsZero() {
				itemBasis = basis
			}
			received := firstTime(item, "first_received_at", "received_at", "first_observed_at")
			if received.IsZero() {
				received = partReceived
			}
			source := firstString(item, "source", "source_group", "kind")
			if source == "" {
				source = sourceLabel
			}
			session := firstString(item, "session", "session_segment", "venue")
			detail := ""
			if firstString(item, "report_nm") != "" {
				detail = strings.Join(nonempty("공시일 "+firstString(item, "date"), "접수번호 "+firstString(item, "rcp_no")), " · ")
			} else if raw, err := json.Marshal(item["data"]); err == nil && string(raw) != "null" {
				detail = string(raw)
				if len(detail) > 500 {
					detail = detail[:500] + "…"
				}
			}
			view.Items = append(view.Items, contextItemView{
				Source: source, Market: data.Market, Session: fallback(session, "해당 없음"),
				BasisTime: timeLabel(itemBasis), FirstReceived: timeLabel(received),
				Summary: firstString(item, "title", "report_nm", "name", "summary", "category", "market_group", "kind"),
				Detail:  detail, Restored: !cutoff.IsZero() && received.After(cutoff),
				At: own, DateOnly: dateOnly,
			})
		}
		out = append(out, view)
	}
	return out
}

// itemOwnTime is the item's first recorded time and whether it is only a day.
func itemOwnTime(item map[string]any) (time.Time, bool) {
	for _, key := range []string{"basis_time", "event_at", "event_time", "published_at", "provider_at", "as_of", "date"} {
		if at := parseContextTime(item[key]); !at.IsZero() {
			return at, len(stringValue(item[key])) == len(time.DateOnly)
		}
	}
	return time.Time{}, false
}

func contextURL(market, symbol string, refresh bool) string {
	return contextURLWithCutoff(market, symbol, refresh, time.Time{}, false)
}

func contextURLWithCutoff(market, symbol string, refresh bool, cutoff time.Time, retro bool) string {
	query := url.Values{"market": {market}, "symbol": {symbol}}
	if refresh {
		query.Set("refresh", "true")
	}
	if !cutoff.IsZero() {
		query.Set("cutoff", cutoff.UTC().Format(time.RFC3339Nano))
	}
	if retro && !cutoff.IsZero() {
		query.Set("price_mode", "retro")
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

func contextValueLabel(value any) string { return stringValue(value) }

func parseContextTime(value any) time.Time {
	if typed, ok := value.(time.Time); ok {
		return typed
	}
	text := stringValue(value)
	if parsed, err := time.Parse(time.RFC3339Nano, text); err == nil {
		return parsed
	}
	if parsed, err := time.ParseInLocation("2006-01-02", text, kst); err == nil {
		return parsed
	}
	return time.Time{}
}

func nonempty(values ...string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			out = append(out, value)
		}
	}
	return out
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
	case []string:
		return strings.Join(typed, " · ")
	case []any:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			if label := strings.TrimSpace(stringValue(item)); label != "" {
				parts = append(parts, label)
			}
		}
		return strings.Join(parts, " · ")
	case fmt.Stringer:
		return typed.String()
	default:
		return ""
	}
}

func firstTime(values map[string]any, keys ...string) time.Time {
	for _, key := range keys {
		if value := values[key]; value != nil {
			if parsed := parseContextTime(value); !parsed.IsZero() {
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
	symbol := autotrader.NormalizeResearchSymbol(selected.Market, query.Get("symbol"))
	if !sameOrigin(r) || err != nil || !ok || query.Get("market") == "" || !autotrader.ValidSymbol(symbol) {
		http.NotFound(w, r)
		return
	}
	cutoff := time.Time{}
	if rawCutoff := query.Get("cutoff"); rawCutoff != "" {
		cutoff, _ = time.Parse(time.RFC3339Nano, rawCutoff)
	}
	retro := query.Get("price_mode") == "retro" && !cutoff.IsZero()
	view := latestContextView{Market: selected.Market, Symbol: symbol, ReadURL: contextURLWithCutoff(selected.Market, symbol, false, cutoff, retro), RefreshURL: contextURLWithCutoff(selected.Market, symbol, true, cutoff, retro)}
	if s.contextReader == nil || (selected.Market != "kr" && selected.Market != "us") {
		view = s.latestContextFor(r.Context(), selected.Market, symbol, time.Time{}, false)
	} else {
		snapshot, _ := s.contextCache.read(r.Context(), selected.Market, symbol, query.Get("refresh") == "true")
		view = latestContextView{Market: selected.Market, Symbol: symbol, ReadURL: contextURLWithCutoff(selected.Market, symbol, false, cutoff, retro), RefreshURL: contextURLWithCutoff(selected.Market, symbol, true, cutoff, retro), Supported: true}
		if snapshot.attemptedAt.IsZero() {
			view.Parts = emptyContextParts(selected.Market, "not_confirmed")
		} else {
			view.Parts = contextParts(snapshot, cutoff, s.contextCache.now())
		}
	}
	var retroCutoff time.Time
	if retro {
		retroCutoff = cutoff
	}
	s.renderContext(w, r, view, parseSince(query), retroCutoff)
}
