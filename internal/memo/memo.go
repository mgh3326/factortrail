// Package memo is a small bounded cache with single-flight loading. The board
// uses it to read an immutable or slowly changing AT answer once instead of on
// every page view (hk 8880).
package memo

import (
	"context"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/observe"
)

// Cache keeps loaded values for TTL (forever when TTL is 0) and holds at most
// Max entries, dropping the oldest first. Concurrent Gets of one key share a
// single load; a waiter leaves on its own context without cancelling the load.
//
// A failed load is kept for ErrTTL only when KeepErr says so (every error when
// KeepErr is nil and ErrTTL is positive); otherwise the next Get loads again.
type Cache[K comparable, V any] struct {
	TTL, ErrTTL time.Duration
	Max         int
	KeepErr     func(error) bool
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu      sync.Mutex
	entries map[K]*entry[V]
	order   []K
}

type entry[V any] struct {
	value   V
	err     error
	at      time.Time
	loading chan struct{}
}

func (c *Cache[K, V]) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Cache[K, V]) fresh(e *entry[V], now time.Time) bool {
	ttl := c.TTL
	if e.err != nil {
		ttl = c.ErrTTL
	} else if ttl == 0 {
		return true
	}
	return now.Sub(e.at) < ttl
}

// Get returns the cached value for key or loads it. The load runs under a
// context that keeps ctx's values (its trace) but not its cancellation, because
// the waiters share its outcome.
func (c *Cache[K, V]) Get(ctx context.Context, key K, load func(context.Context) (V, error)) (V, error) {
	for {
		c.mu.Lock()
		if c.entries == nil {
			c.entries = make(map[K]*entry[V])
		}
		e := c.entries[key]
		switch {
		case e != nil && e.loading != nil:
			done := e.loading
			c.mu.Unlock()
			// The wait is time blocked on the shared read.
			stop := observe.ATWait(ctx)
			select {
			case <-done:
				stop()
				continue
			case <-ctx.Done():
				stop()
				var zero V
				return zero, ctx.Err()
			}
		case e != nil && c.fresh(e, c.now()):
			value, err := e.value, e.err
			c.mu.Unlock()
			return value, err
		}
		if e == nil {
			e = &entry[V]{}
			c.entries[key] = e
			c.order = append(c.order, key)
			c.evict(key)
		}
		done := make(chan struct{})
		e.loading = done
		c.mu.Unlock()

		return c.finish(key, e, done, load, ctx)
	}
}

// finish runs the load for the entry this Get owns and publishes its outcome.
// A panic in load removes the entry and wakes the waiters before it propagates.
func (c *Cache[K, V]) finish(key K, e *entry[V], done chan struct{}, load func(context.Context) (V, error), ctx context.Context) (V, error) {
	var value V
	var err error
	completed := false
	defer func() {
		c.mu.Lock()
		keep := completed && (err == nil || (c.ErrTTL > 0 && (c.KeepErr == nil || c.KeepErr(err))))
		if keep {
			e.value, e.err, e.at = value, err, c.now()
			e.loading = nil
		} else if c.entries[key] == e {
			delete(c.entries, key)
			c.forget(key)
		}
		c.mu.Unlock()
		close(done)
	}()
	value, err = load(context.WithoutCancel(ctx))
	completed = true
	return value, err
}

// evict drops the oldest idle entries beyond Max. keep is the entry being
// added. Callers hold mu.
func (c *Cache[K, V]) evict(keep K) {
	for c.Max > 0 && len(c.entries) > c.Max {
		dropped := false
		for i, key := range c.order {
			if key == keep || c.entries[key].loading != nil {
				continue
			}
			delete(c.entries, key)
			c.order = append(c.order[:i], c.order[i+1:]...)
			dropped = true
			break
		}
		if !dropped {
			return
		}
	}
}

func (c *Cache[K, V]) forget(key K) {
	for i, k := range c.order {
		if k == key {
			c.order = append(c.order[:i], c.order[i+1:]...)
			return
		}
	}
}
