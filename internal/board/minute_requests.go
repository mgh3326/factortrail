package board

import (
	"context"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const liveRSIStaleAfter = 10 * time.Minute

type requestCacheKey struct {
	autotrader.MinuteRequestKey
	SessionDate string
}

type requestCacheEntry struct {
	status    autotrader.MinuteRequestStatus
	requested bool
	expires   time.Time
}

// minuteRequestCoordinator joins concurrent page loads and holds a short
// server-side result cache. AT remains the longer lived source of truth.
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

func (c *minuteRequestCoordinator) start(key requestCacheKey, now time.Time) autotrader.MinuteRequestStatus {
	if c.client == nil {
		return autotrader.MinuteRequestStatus{Key: key.MinuteRequestKey, State: "expired"}
	}
	c.mu.Lock()
	c.prune(now)
	entry, ok := c.cache[key]
	if ok && (entry.requested || now.Before(entry.expires)) {
		c.mu.Unlock()
		return entry.status
	}
	entry = requestCacheEntry{status: autotrader.MinuteRequestStatus{Key: key.MinuteRequestKey, State: "queued"}, requested: true}
	c.cache[key] = entry
	c.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		status, err := c.client.Submit(ctx, key.MinuteRequestKey)
		c.mu.Lock()
		defer c.mu.Unlock()
		current := c.cache[key]
		current.requested = false
		current.expires = time.Now().Add(30 * time.Second)
		if err == nil {
			current.status = status
		} else {
			current.status = autotrader.MinuteRequestStatus{Key: key.MinuteRequestKey, State: "expired"}
		}
		c.cache[key] = current
	}()
	return entry.status
}

func (c *minuteRequestCoordinator) status(ctx context.Context, key requestCacheKey, now time.Time) autotrader.MinuteRequestStatus {
	if c.client == nil {
		return autotrader.MinuteRequestStatus{Key: key.MinuteRequestKey, State: "expired"}
	}
	c.mu.Lock()
	c.prune(now)
	entry, ok := c.cache[key]
	if ok && entry.requested {
		c.mu.Unlock()
		return entry.status
	}
	c.mu.Unlock()
	status, err := c.client.Status(ctx, key.MinuteRequestKey)
	if err != nil || status.State == "expired" {
		return c.start(key, now)
	}
	c.mu.Lock()
	c.cache[key] = requestCacheEntry{status: status, expires: now.Add(30 * time.Second)}
	c.mu.Unlock()
	return status
}

type requestSpec struct {
	venue, session string
}

// activeMinuteRequestSpecs returns only endpoint-supported windows. Weekdays
// follow the board's published-session behavior; no request is made overnight
// or on weekends.
func activeMinuteRequestSpecs(market string, now time.Time) []requestSpec {
	switch market {
	case "kr":
		t := now.In(kst)
		if t.Weekday() == time.Saturday || t.Weekday() == time.Sunday {
			return nil
		}
		minute := t.Hour()*60 + t.Minute()
		switch {
		case minute >= 8*60 && minute < 8*60+50:
			return []requestSpec{{"NTX", "NXT_PRE"}}
		case minute >= 9*60 && minute < 15*60+20:
			return []requestSpec{{"KRX", "KRX_REGULAR"}, {"NTX", "NXT_OVERLAP"}}
		case minute >= 15*60+20 && minute < 15*60+30:
			return []requestSpec{{"KRX", "KRX_REGULAR"}}
		case minute >= 15*60+40 && minute < 16*60:
			return []requestSpec{{"NTX", "NXT_POST"}}
		case minute >= 16*60 && minute < 20*60:
			return []requestSpec{{"NTX", "NXT_POST"}, {"KRX", "KRX_AFTER"}}
		default:
			return nil
		}
	case "us":
		t := now.In(etLoc)
		if t.Weekday() == time.Saturday || t.Weekday() == time.Sunday {
			return nil
		}
		minute := t.Hour()*60 + t.Minute()
		session := ""
		switch {
		case minute >= 4*60 && minute < 9*60+30:
			session = "US_PRE"
		case minute >= 9*60+30 && minute < 16*60:
			session = "US_REGULAR"
		case minute >= 16*60 && minute < 20*60:
			session = "US_POST"
		}
		if session == "" {
			return nil
		}
		return []requestSpec{{"NASD", session}, {"NYSE", session}, {"AMEX", session}}
	default:
		return nil
	}
}

func (s server) requestMissingRSI(ctx context.Context, market, symbol string, bars []MinuteBar, values []liveRSIValue, now time.Time, start bool) []liveRSIValue {
	specs := activeMinuteRequestSpecs(market, now)
	if len(specs) == 0 {
		return values
	}
	if market == "us" && len(bars) == 0 {
		venueSource, ok := s.rsi.(MinuteVenueSource)
		if !ok {
			return values
		}
		venue, err := venueSource.ReadListingVenue(ctx, symbol)
		if err != nil {
			return values
		}
		filtered := specs[:0]
		for _, spec := range specs {
			if spec.venue == venue {
				filtered = append(filtered, spec)
			}
		}
		if len(filtered) == 0 {
			return []liveRSIValue{{Venue: venue, Reason: "미지원"}}
		}
		specs = filtered
	}
	latest := make(map[string]time.Time)
	for _, bar := range bars {
		if bar.At.After(latest[bar.Venue]) {
			latest[bar.Venue] = bar.At
		}
	}
	if len(bars) == 0 && len(specs) > 1 {
		// With no stored venue evidence, make one deterministic request. A
		// subsequent load can request another venue only if its bars are known.
		specs = specs[:1]
	}
	for _, spec := range specs {
		last := latest[spec.venue]
		if len(bars) > 0 && last.IsZero() {
			continue
		}
		if !last.IsZero() && now.Sub(last) <= liveRSIStaleAfter {
			continue
		}
		key := autotrader.MinuteRequestKey{Market: market, Symbol: symbol, Venue: spec.venue, Session: spec.session}
		cacheKey := requestCacheKey{MinuteRequestKey: key, SessionDate: marketSessionDate(market, now)}
		var status autotrader.MinuteRequestStatus
		if start {
			status = s.requests.start(cacheKey, now)
		} else {
			status = s.requests.status(ctx, cacheKey, now)
		}
		found := false
		for i := range values {
			if values[i].Venue == spec.venue {
				values[i].RequestState = status.State
				if values[i].LastBarAt == nil && status.LastBarTime != nil {
					values[i].LastBarAt = status.LastBarTime
				}
				found = true
			}
		}
		if !found {
			values = append(values, liveRSIValue{Venue: spec.venue, Reason: "오늘 분봉 없음", RequestState: status.State, LastBarAt: status.LastBarTime})
		}
	}
	return values
}

func marketSessionDate(market string, now time.Time) string {
	switch market {
	case "kr":
		return now.In(kst).Format("2006-01-02")
	case "us":
		return now.In(etLoc).Format("2006-01-02")
	default:
		return ""
	}
}
