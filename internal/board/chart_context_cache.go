package board

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const (
	chartContextParallel = 4
	chartContextCapacity = 4096
	chartContextTTL      = 6 * time.Hour
	chartContextRetry    = time.Minute
	// chartContextLoadLimit bounds the background load of one chart's bars.
	chartContextLoadLimit = 2 * time.Minute
)

// chartContextWait is how long a request for all bars waits for them; it stays
// under the server's shutdown timeout. The load goes on after it.
var chartContextWait = 3 * time.Second

type panelSlot struct {
	at       int64
	close    time.Time
	calendar bool
}

type chartContextKey struct {
	market, symbol string
	slot           panelSlot
}

type chartContextEntry struct {
	value   autotrader.MarketContext
	close   time.Time
	reason  string
	expires time.Time
}

type chartContextCache struct {
	mu       sync.Mutex
	entries  map[chartContextKey]chartContextEntry
	inFlight map[chartContextKey]bool
	missing  time.Time
	// loaded is closed and replaced when a load ends. limited holds back the
	// load of further bars after the AT API said it is rate limiting.
	loaded  chan struct{}
	limited time.Time
	// loaders are the all-bars loads still running, by market, symbol and
	// slot set.
	loaders map[chartContextLoaderKey]chan struct{}
}

func newChartContextCache() *chartContextCache {
	return &chartContextCache{
		entries: make(map[chartContextKey]chartContextEntry), inFlight: make(map[chartContextKey]bool),
		loaded: make(chan struct{}), loaders: make(map[chartContextLoaderKey]chan struct{}),
	}
}

// chartContextLoaderKey names one all-bars load so two requests for the same
// market, symbol and slot set share it.
type chartContextLoaderKey struct {
	market, symbol, slots string
}

func chartContextSlotsKey(market, symbol string, slots []panelSlot) chartContextLoaderKey {
	sorted := append([]panelSlot(nil), slots...)
	slices.SortFunc(sorted, func(a, b panelSlot) int {
		if c := cmp.Compare(a.at, b.at); c != 0 {
			return c
		}
		if c := a.close.Compare(b.close); c != 0 {
			return c
		}
		if a.calendar == b.calendar {
			return 0
		}
		if a.calendar {
			return 1
		}
		return -1
	})
	parts := make([]string, len(sorted))
	for i, slot := range sorted {
		calendar := "0"
		if slot.calendar {
			calendar = "1"
		}
		parts[i] = strconv.FormatInt(slot.at, 10) + "/" + strconv.FormatInt(slot.close.UnixNano(), 10) + "/" + calendar
	}
	return chartContextLoaderKey{market: market, symbol: symbol, slots: strings.Join(parts, ",")}
}

type chartContextResponse struct {
	Panes   []chartPane `json:"panes"`
	Pending bool        `json:"pending"`
	Retry   bool        `json:"retry"`
}

type chartContextReader interface {
	MarketContext(context.Context, string, string, time.Time) (autotrader.MarketContext, error)
}

type chartSessionReader interface {
	SessionObservation(context.Context, *autotrader.SessionObservationParams) (autotrader.Result, error)
}

// WithChartContextCalendar configures the regular close used by the KR
// market-context panel.
func WithChartContextCalendar(calendar chartSessionReader) Option {
	return func(s *server) { s.chartCalendar = calendar }
}

func (s server) loadChartContext(ctx context.Context, data *chartData, now time.Time) chartContextResponse {
	if data.Market == "binance" && s.binancePositioning != nil {
		return s.loadBinancePositioning(ctx, data, now)
	}
	if s.latestMinutes == nil {
		markPanelUnavailable(data, "api_missing")
		return chartContextResponse{Panes: data.Panes[1:]}
	}
	return s.chartContexts.read(ctx, s.latestMinutes, s.chartCalendar, data, now)
}

// loadAllChartContext loads every missing bar of the chart for one request, so
// the page does not have to poll to move the load along (hk 9185). It waits up
// to chartContextWait. Binance history is already one stored read.
func (s server) loadAllChartContext(ctx context.Context, data *chartData, now time.Time) {
	market := retroMarket(data.Market)
	if data.Market == "binance" && s.binancePositioning != nil || s.latestMinutes == nil || market != "kr" && market != "crypto" {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		load, cancel := context.WithTimeout(context.WithoutCancel(ctx), chartContextLoadLimit)
		defer cancel()
		s.chartContexts.loadAll(load, s.latestMinutes, s.chartCalendar, market, data.Symbol, data.panelSlots, now)
	}()
	wait := time.NewTimer(chartContextWait)
	defer wait.Stop()
	select {
	case <-done:
	case <-wait.C:
	case <-ctx.Done():
	}
}

// loadAll keeps up to chartContextParallel loads going, newest first, until no
// bar is missing, the API is missing or rate limiting, or ctx ends. Two callers
// for the same market, symbol and slot set share one loader and its deadline.
func (cache *chartContextCache) loadAll(ctx context.Context, reader chartContextReader, calendar chartSessionReader, market, symbol string, slots []panelSlot, now time.Time) {
	key := chartContextSlotsKey(market, symbol, slots)
	cache.mu.Lock()
	if cache.loaders == nil {
		cache.loaders = make(map[chartContextLoaderKey]chan struct{})
	}
	if done, running := cache.loaders[key]; running {
		cache.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		return
	}
	done := make(chan struct{})
	cache.loaders[key] = done
	cache.mu.Unlock()
	defer func() {
		cache.mu.Lock()
		delete(cache.loaders, key)
		close(done)
		cache.mu.Unlock()
	}()
	for ctx.Err() == nil {
		cache.mu.Lock()
		wall := time.Now()
		if wall.Before(cache.missing) {
			cache.mu.Unlock()
			return
		}
		waiting := cache.schedule(ctx, reader, calendar, market, symbol, slots, now)
		loaded := cache.loaded
		cache.mu.Unlock()
		if !waiting {
			return
		}
		select {
		case <-loaded:
		case <-ctx.Done():
		}
	}
}

// schedule starts loads for missing bars up to the shared limit and reports
// whether any bar is still missing. It starts nothing while the AT API is rate
// limiting. The caller holds cache.mu.
func (cache *chartContextCache) schedule(ctx context.Context, reader chartContextReader, calendar chartSessionReader, market, symbol string, slots []panelSlot, now time.Time) bool {
	wall := time.Now()
	if wall.Before(cache.limited) {
		return false
	}
	missing := false
	for i := len(slots) - 1; i >= 0; i-- {
		key := chartContextKey{market: market, symbol: symbol, slot: slots[i]}
		if wall.Before(cache.entries[key].expires) {
			continue
		}
		missing = true
		if cache.inFlight[key] || len(cache.inFlight) >= chartContextParallel {
			continue
		}
		cache.inFlight[key] = true
		readCtx, cancel := slotReadContext(ctx)
		go func() {
			defer cancel()
			cache.load(readCtx, reader, calendar, key, now)
		}()
	}
	return missing
}

// slotReadContext detaches a slot read from the caller's cancellation while
// keeping a loader's deadline; the slot read adds its own MarketContextTimeout.
func slotReadContext(ctx context.Context) (context.Context, context.CancelFunc) {
	detached := context.WithoutCancel(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(detached, deadline)
	}
	return detached, func() {}
}

// Each poll schedules a bounded batch, newest first. It returns the cache
// immediately. Slots in flight are shared by all tabs on this board.
func (cache *chartContextCache) read(ctx context.Context, reader chartContextReader, calendar chartSessionReader, data *chartData, now time.Time) chartContextResponse {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	wall := time.Now()
	if wall.Before(cache.missing) {
		markPanelUnavailable(data, "api_missing")
		return chartContextResponse{Panes: data.Panes[1:], Retry: true}
	}
	market := retroMarket(data.Market)
	if market != "kr" && market != "crypto" {
		return chartContextResponse{Panes: data.Panes[1:]}
	}
	response := chartContextResponse{}
	for _, slot := range data.panelSlots {
		key := chartContextKey{market: market, symbol: data.Symbol, slot: slot}
		entry, ok := cache.entries[key]
		if !ok || !wall.Before(entry.expires) {
			response.Pending = true
		}
		if !ok {
			continue
		}
		response.Retry = response.Retry || entry.expires.Sub(wall) <= chartContextRetry
		if entry.reason != "" {
			for i := range data.Panes[1:] {
				p := &data.Panes[i+1]
				if p.HiddenReason == "" {
					p.Statuses = append(p.Statuses, paneStatus{Time: slot.at, Part: p.ID, Status: "unavailable", Reason: entry.reason})
				}
			}
			continue
		}
		data.addContext(slot.at, entry.close, entry.value)
	}
	cache.schedule(context.WithoutCancel(ctx), reader, calendar, market, data.Symbol, data.panelSlots, now)
	response.Panes = data.Panes[1:]
	return response
}

// Refresh only the live context, once per symbol within the retry window.
func (cache *chartContextCache) refreshBinance(ctx context.Context, reader chartContextReader, symbol string, now time.Time) bool {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	key := chartContextKey{market: "crypto", symbol: symbol}
	wall := time.Now()
	if cache.inFlight[key] {
		return true
	}
	if wall.Before(cache.entries[key].expires) || wall.Before(cache.missing) || wall.Before(cache.limited) || len(cache.inFlight) >= chartContextParallel {
		return false
	}
	cache.inFlight[key] = true
	go cache.load(context.WithoutCancel(ctx), reader, nil, key, now)
	return true
}

func (cache *chartContextCache) load(parent context.Context, reader chartContextReader, calendar chartSessionReader, key chartContextKey, now time.Time) {
	ctx, cancel := context.WithTimeout(parent, autotrader.MarketContextTimeout)
	defer cancel()
	deadline, hasDeadline := parent.Deadline()
	expired := func() bool {
		return parent.Err() != nil || hasDeadline && !time.Now().Before(deadline)
	}
	entry := chartContextEntry{close: key.slot.close}
	ttl := chartContextTTL
	if key.slot.close.IsZero() {
		entry.close, ttl = now, chartContextRetry
	}
	if key.slot.calendar {
		entry.close = krChartClose(ctx, calendar, key.symbol, key.slot.close)
		if entry.close.IsZero() {
			entry.reason, ttl = "calendar_unavailable", chartContextRetry
		} else if entry.close.After(now) {
			entry.reason, ttl = "open_bar", chartContextRetry
		}
	}
	if entry.reason == "" && !expired() {
		value, err := reader.MarketContext(ctx, key.market, key.symbol, entry.close)
		if !expired() {
			entry.value = value
			switch {
			case apiMissing(err):
				entry.reason, ttl = "api_missing", chartContextRetry
			case err != nil:
				entry.reason, ttl = "read_failed", chartContextRetry
			case retryContextPart(value):
				ttl = chartContextRetry
			}
			if rateLimited(value, err) {
				cache.mu.Lock()
				cache.limited = time.Now().Add(chartContextRetry)
				cache.mu.Unlock()
			}
		}
	}
	wall := time.Now()
	cache.mu.Lock()
	defer cache.mu.Unlock()
	delete(cache.inFlight, key)
	close(cache.loaded)
	cache.loaded = make(chan struct{})
	// The loader's own deadline ended this read before it had an answer: the
	// bar stays missing rather than becoming an unavailable entry.
	if expired() {
		return
	}
	entry.expires = wall.Add(ttl)
	if len(cache.entries) >= chartContextCapacity {
		for k, v := range cache.entries {
			if !wall.Before(v.expires) {
				delete(cache.entries, k)
			}
		}
		if len(cache.entries) >= chartContextCapacity {
			for k := range cache.entries {
				delete(cache.entries, k)
				break
			}
		}
	}
	if entry.reason == "api_missing" {
		cache.missing = entry.expires
	}
	cache.entries[key] = entry
}

func retryContextPart(value autotrader.MarketContext) bool {
	for _, part := range []autotrader.MarketContextPart{
		value.FundingRate, value.OpenInterest, value.SymbolInvestorFlow, value.MarketInvestorFlow, value.ProgramTrading,
	} {
		if part.Status == "not_available" && part.Reason != "no_data_at_as_of" {
			return true
		}
	}
	return false
}

func rateLimited(value autotrader.MarketContext, err error) bool {
	var call *autotrader.CallError
	if errors.As(err, &call) && call.Status == http.StatusTooManyRequests {
		return true
	}
	for _, part := range []autotrader.MarketContextPart{
		value.FundingRate, value.OpenInterest, value.SymbolInvestorFlow, value.MarketInvestorFlow, value.ProgramTrading,
	} {
		if part.Status == "not_available" && part.Reason == "rate_limited" {
			return true
		}
	}
	return false
}

func krChartClose(ctx context.Context, calendar chartSessionReader, symbol string, day time.Time) time.Time {
	if calendar == nil {
		return time.Time{}
	}
	y, m, d := day.In(kst).Date()
	market := autotrader.SessionObservationParamsMarketKr
	query := autotrader.SessionObservationParams{
		Date: openapi_types.Date{Time: time.Date(y, m, d, 0, 0, 0, 0, time.UTC)}, Market: &market, Symbols: &symbol,
	}
	rows, _, err := readChartPages[autotrader.SessionObservationRow](func(cursor *string) (autotrader.Result, error) {
		query.Cursor = cursor
		return calendar.SessionObservation(ctx, &query)
	})
	if err != nil {
		return time.Time{}
	}
	for _, row := range rows {
		if row.Symbol == symbol && row.Venue != nil && *row.Venue == "KRX" &&
			row.Session == autotrader.SessionObservationRowSessionKRXREGULAR && row.SessionEnd != nil &&
			row.Phase != autotrader.SessionObservationRowPhaseUnknown && row.Phase != autotrader.SessionObservationRowPhaseNotTradingDay {
			return *row.SessionEnd
		}
	}
	return time.Time{}
}

func apiMissing(err error) bool {
	var call *autotrader.CallError
	return errors.As(err, &call) && (call.Status == http.StatusNotFound || call.Code == autotrader.ErrorCodeFeatureOff)
}
