package board

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const liveRSIStaleAfter = 10 * time.Minute

type requestCacheKey struct {
	autotrader.MinuteRequestKey
	SessionDate string
}
type requestCacheEntry struct {
	status           autotrader.MinuteRequestStatus
	requested        bool
	submitted        bool
	expires, updated time.Time
}
type minuteRequestCoordinator struct {
	client *autotrader.MinuteRequests
	mu     sync.Mutex
	cache  map[requestCacheKey]requestCacheEntry
}

func newMinuteRequestCoordinator(client *autotrader.MinuteRequests) *minuteRequestCoordinator {
	return &minuteRequestCoordinator{client: client, cache: make(map[requestCacheKey]requestCacheEntry)}
}
func (c *minuteRequestCoordinator) prune(now time.Time) {
	for key, entry := range c.cache {
		if !entry.requested && !now.Before(entry.expires) {
			delete(c.cache, key)
		}
	}
}

func (c *minuteRequestCoordinator) start(ctx context.Context, key requestCacheKey, now time.Time) autotrader.MinuteRequestStatus {
	if c.client == nil {
		return autotrader.MinuteRequestStatus{Key: key.MinuteRequestKey, State: "unavailable"}
	}
	c.mu.Lock()
	c.prune(now)
	entry, ok := c.cache[key]
	if ok && (entry.requested || entry.submitted && now.Before(entry.expires) || entry.status.State != "expired" && entry.status.State != "unavailable" && now.Before(entry.expires)) {
		c.mu.Unlock()
		observe.CacheUsed(ctx, entry.updated)
		return entry.status
	}
	entry = requestCacheEntry{status: autotrader.MinuteRequestStatus{Key: key.MinuteRequestKey, State: "queued"}, requested: true, submitted: true, updated: now}
	c.cache[key] = entry
	c.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(observe.DetachAT(ctx), 4*time.Second)
		defer cancel()
		status, err := c.client.Submit(ctx, key.MinuteRequestKey)
		c.mu.Lock()
		defer c.mu.Unlock()
		current := c.cache[key]
		current.requested = false
		current.updated = time.Now()
		current.expires = current.updated.Add(30 * time.Second)
		if err == nil {
			current.status = status
		} else {
			slog.Warn("live RSI minute request failed", "market", key.Market, "venue", key.Venue, "session", key.Session)
			current.status = autotrader.MinuteRequestStatus{Key: key.MinuteRequestKey, State: "unavailable"}
		}
		c.cache[key] = current
	}()
	return entry.status
}

func (c *minuteRequestCoordinator) status(ctx context.Context, key requestCacheKey, now time.Time) autotrader.MinuteRequestStatus {
	if c.client == nil {
		return autotrader.MinuteRequestStatus{Key: key.MinuteRequestKey, State: "unavailable"}
	}
	c.mu.Lock()
	c.prune(now)
	entry, ok := c.cache[key]
	if ok && (entry.requested || now.Before(entry.expires)) {
		c.mu.Unlock()
		observe.CacheUsed(ctx, entry.updated)
		return entry.status
	}
	c.mu.Unlock()
	status, err := c.client.Status(ctx, key.MinuteRequestKey)
	if err != nil {
		slog.Warn("live RSI minute status unavailable", "market", key.Market, "venue", key.Venue, "session", key.Session)
		c.mu.Lock()
		c.cache[key] = requestCacheEntry{status: autotrader.MinuteRequestStatus{Key: key.MinuteRequestKey, State: "unavailable"}, expires: now.Add(5 * time.Second), updated: now}
		c.mu.Unlock()
		return autotrader.MinuteRequestStatus{Key: key.MinuteRequestKey, State: "unavailable"}
	}
	if status.State != "expired" {
		c.mu.Lock()
		c.cache[key] = requestCacheEntry{status: status, expires: now.Add(10 * time.Second), updated: now}
		c.mu.Unlock()
	}
	return status
}

func (s server) requestMissingRSI(ctx context.Context, market, symbol string, bars []MinuteBar, values []liveRSIValue, now time.Time, start bool) []liveRSIValue {
	// A disabled feature stays invisible and cannot trigger auxiliary lookups.
	if s.requests.client == nil || s.sessions == nil {
		return values
	}
	open, err := s.sessions.CurrentMinuteRequestSessions(ctx, market, symbol, now)
	if err != nil {
		return values
	}
	for _, session := range open {
		if now.Before(session.Start) || !now.Before(session.End) {
			continue
		}
		key := autotrader.MinuteRequestKey{Market: market, Symbol: symbol, Venue: session.Venue, Session: session.Session}
		cacheKey := requestCacheKey{MinuteRequestKey: key, SessionDate: marketSessionDate(market, now)}
		latest := time.Time{}
		for _, bar := range bars {
			if bar.Venue == session.Venue && !bar.At.Before(session.Start) && bar.At.Before(session.End) && bar.At.Before(now) && bar.At.After(latest) {
				latest = bar.At
			}
		}
		if !latest.IsZero() && now.Sub(latest) <= liveRSIStaleAfter {
			status := s.requests.status(ctx, cacheKey, now)
			if status.State == "queued" || status.State == "collecting" {
				values = setMinuteRequestState(values, session.Venue, status)
			}
			continue
		}
		status := autotrader.MinuteRequestStatus{Key: key, State: "needs_request"}
		if start {
			status = s.requests.start(ctx, cacheKey, now)
		} else if !liveRSIHasRequest(values, session.Venue) {
			status = s.requests.status(ctx, cacheKey, now)
		}
		values = setMinuteRequestState(values, session.Venue, status)
	}
	return values
}

func setMinuteRequestState(values []liveRSIValue, venue string, status autotrader.MinuteRequestStatus) []liveRSIValue {
	for i := range values {
		if values[i].Venue == venue {
			values[i].RequestState = status.State
			if values[i].LastBarAt == nil {
				values[i].LastBarAt = status.LastBarTime
			}
			return values
		}
	}
	return append(values, liveRSIValue{Venue: venue, Reason: "오늘 분봉 없음", RequestState: status.State, LastBarAt: status.LastBarTime})
}

func liveRSIHasRequest(values []liveRSIValue, venue string) bool {
	for _, v := range values {
		if v.Venue == venue && v.RequestState != "" {
			return true
		}
	}
	return false
}
func marketSessionDate(market string, now time.Time) string {
	if market == "us" {
		return now.In(etLoc).Format("2006-01-02")
	}
	if market == "kr" {
		return now.In(kst).Format("2006-01-02")
	}
	return ""
}
