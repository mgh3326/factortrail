// Package collectionusage records the most recent Factortrail read of an AT
// collection. It is best-effort telemetry and never controls a data read.
package collectionusage

import (
	"context"
	"sort"
	"sync"
	"time"
)

type key struct{ kind, collection string }

type Usage struct {
	mu    sync.RWMutex
	last  map[key]Hit
	store Store
}

type Store interface {
	Record(context.Context, Hit) error
	Snapshot(context.Context) ([]Hit, error)
}

type Hit struct {
	Kind       string
	Collection string
	LastUsed   time.Time
	Count      uint64
}

func New() *Usage { return &Usage{last: make(map[key]Hit)} }

func NewWithStore(store Store) *Usage { return &Usage{last: make(map[key]Hit), store: store} }

func (u *Usage) Shared() bool {
	if u == nil {
		return false
	}
	u.mu.RLock()
	defer u.mu.RUnlock()
	return u.store != nil
}

// Default is shared by the board and MCP handlers in one Factortrail process.
var Default = New()

func (u *Usage) Record(kind, collection string, at time.Time) {
	if u == nil || (kind != "board" && kind != "mcp") || collection == "" || at.IsZero() {
		return
	}
	u.mu.Lock()
	if u.last == nil {
		u.last = make(map[key]Hit)
	}
	k := key{kind: kind, collection: collection}
	hit := u.last[k]
	hit.Kind, hit.Collection = kind, collection
	hit.Count++
	if at.After(hit.LastUsed) {
		hit.LastUsed = at
	}
	u.last[k] = hit
	store := u.store
	u.mu.Unlock()
	if store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_ = store.Record(ctx, Hit{Kind: kind, Collection: collection, LastUsed: at, Count: 1})
	}
}

func (u *Usage) LastUsed(kind, collection string) (time.Time, bool) {
	if u == nil {
		return time.Time{}, false
	}
	u.mu.RLock()
	defer u.mu.RUnlock()
	hit, ok := u.last[key{kind: kind, collection: collection}]
	return hit.LastUsed, ok
}

func (u *Usage) Snapshot() []Hit {
	if u == nil {
		return nil
	}
	u.mu.RLock()
	defer u.mu.RUnlock()
	out := make([]Hit, 0, len(u.last))
	for k, hit := range u.last {
		hit.Kind, hit.Collection = k.kind, k.collection
		out = append(out, hit)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Collection < out[j].Collection
	})
	return out
}

// Refresh merges persisted hits into this process's snapshot. Storage failure
// leaves the local observations available to the tab.
func (u *Usage) Refresh(ctx context.Context) {
	if u == nil {
		return
	}
	u.mu.RLock()
	store := u.store
	u.mu.RUnlock()
	if store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	hits, err := store.Snapshot(ctx)
	if err != nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, hit := range hits {
		k := key{kind: hit.Kind, collection: hit.Collection}
		current := u.last[k]
		if hit.LastUsed.After(current.LastUsed) {
			current.LastUsed = hit.LastUsed
		}
		if hit.Count > current.Count {
			current.Count = hit.Count
		}
		current.Kind, current.Collection = hit.Kind, hit.Collection
		u.last[k] = current
	}
}
