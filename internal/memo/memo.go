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
// Max idle entries. Only storing a value or a kept error evicts the oldest
// other idle entry. Each running load can occupy one extra slot until it ends.
// Concurrent Gets of one key share a single load; a waiter leaves on its own
// context without cancelling the load.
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
	loading int
}

type entry[V any] struct {
	value  V
	err    error
	at     time.Time
	flight *flight[V]
	// checked is when the last Revalidate of value ended; revalidating marks
	// one in progress. version increases whenever a value is stored for the
	// entry so a reload started before that store drops its older result.
	checked      time.Time
	revalidating bool
	version      uint64
}

// flight is one load in progress. Its outcome is handed to every Get that
// waited on it, kept or not, so N waiters of a failing key see one failure
// instead of running N loads in turn.
type flight[V any] struct {
	done      chan struct{}
	value     V
	err       error
	completed bool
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
	return c.GetWithin(ctx, key, 0, load, nil)
}

// GetWithin behaves like Get, except that a caller joining a load already
// running for key waits at most wait for it. If the wait ends first, early is
// asked for an answer to return instead; ok=true returns that answer without
// changing the cache or stopping the running load. When early declines (or is
// nil), the caller keeps waiting on the same load. A load this call starts
// itself is awaited like Get.
func (c *Cache[K, V]) GetWithin(ctx context.Context, key K, wait time.Duration, load func(context.Context) (V, error), early func(context.Context) (V, error, bool)) (V, error) {
	for {
		c.mu.Lock()
		if c.entries == nil {
			c.entries = make(map[K]*entry[V])
		}
		e := c.entries[key]
		switch {
		case e != nil && e.flight != nil:
			f := e.flight
			c.mu.Unlock()
			if wait > 0 {
				stop := observe.ATWait(ctx)
				timer := time.NewTimer(wait)
				select {
				case <-f.done:
					timer.Stop()
					stop()
					if f.completed {
						return f.value, f.err
					}
					continue
				case <-ctx.Done():
					timer.Stop()
					stop()
					var zero V
					return zero, ctx.Err()
				case <-timer.C:
					stop()
					wait = 0
					if early != nil {
						select {
						case <-f.done:
							if f.completed {
								return f.value, f.err
							}
							continue // the owner panicked: load again
						default:
						}
						// A load ending at this instant wakes on another
						// goroutine; let its turn come before asking early.
						time.Sleep(time.Nanosecond)
						select {
						case <-f.done:
							if f.completed {
								return f.value, f.err
							}
							continue // the owner panicked: load again
						default:
						}
						if value, err, ok := early(ctx); ok {
							select {
							case <-f.done:
								if f.completed && f.err == nil {
									return f.value, nil
								}
							default:
							}
							return value, err
						}
					}
				}
			}
			// The wait is time blocked on the shared read.
			stop := observe.ATWait(ctx)
			select {
			case <-f.done:
				stop()
				if f.completed {
					return f.value, f.err
				}
				continue // the owner panicked: load again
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
		}
		f := &flight[V]{done: make(chan struct{})}
		e.flight = f
		c.loading++
		c.mu.Unlock()

		return c.finish(key, e, f, load, ctx)
	}
}

// Put holds value for key, as a load that just succeeded would. A load already
// running for key publishes its own outcome instead.
func (c *Cache[K, V]) Put(key K, value V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[K]*entry[V])
	}
	e := c.entries[key]
	if e == nil {
		e = &entry[V]{}
		c.entries[key] = e
		c.order = append(c.order, key)
		c.evict(key)
	}
	if e.flight == nil {
		e.value, e.err, e.at = value, nil, c.now()
		e.version++
	}
}

// DeleteFunc drops the held values drop reports true for. Loads in progress are
// left alone.
func (c *Cache[K, V]) DeleteFunc(drop func(K, V) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, e := range c.entries {
		if e.flight == nil && e.err == nil && drop(key, e.value) {
			delete(c.entries, key)
			c.forget(key)
		}
	}
}

// Revalidate reloads a held value in the background once it was last loaded or
// checked at least after ago. The caller never waits: Get keeps answering the
// held value, a successful load replaces it and a failed one keeps it. One
// reload runs per key; a key with no held value is left alone.
func (c *Cache[K, V]) Revalidate(ctx context.Context, key K, after time.Duration, load func(context.Context) (V, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[key]
	if e == nil || e.flight != nil || e.err != nil || e.revalidating {
		return
	}
	now := c.now()
	if now.Sub(e.at) < after || now.Sub(e.checked) < after {
		return
	}
	e.revalidating = true
	version := e.version
	ctx = context.WithoutCancel(ctx)
	go func() {
		var value V
		ok := false
		defer func() {
			// This goroutine has no request to recover a panic for it.
			_ = recover()
			c.mu.Lock()
			defer c.mu.Unlock()
			e.revalidating, e.checked = false, c.now()
			if ok && c.entries[key] == e && e.flight == nil && e.version == version {
				e.value, e.at = value, e.checked
				e.version++
			}
		}()
		loaded, err := load(ctx)
		value, ok = loaded, err == nil
	}()
}

// finish runs the load for the entry this Get owns and publishes its outcome.
// A panic in load removes the entry and wakes the waiters before it propagates.
func (c *Cache[K, V]) finish(key K, e *entry[V], f *flight[V], load func(context.Context) (V, error), ctx context.Context) (V, error) {
	defer func() {
		c.mu.Lock()
		c.loading--
		keep := f.completed && (f.err == nil || (c.ErrTTL > 0 && (c.KeepErr == nil || c.KeepErr(f.err))))
		if keep {
			e.value, e.err, e.at = f.value, f.err, c.now()
			e.version++
			e.flight = nil
			c.evict(key)
		} else if c.entries[key] == e {
			delete(c.entries, key)
			c.forget(key)
		}
		c.mu.Unlock()
		close(f.done)
	}()
	value, err := load(context.WithoutCancel(ctx))
	f.value, f.err, f.completed = value, err, true
	return value, err
}

// evict drops the oldest idle entries beyond Max. keep is the entry being
// added. Callers hold mu.
func (c *Cache[K, V]) evict(keep K) {
	for c.Max > 0 && len(c.entries)-c.loading > c.Max {
		dropped := false
		for i, key := range c.order {
			if key == keep || c.entries[key].flight != nil {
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
