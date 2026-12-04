// Package collectionusage records the most recent Factortrail read of an AT
// collection. It is best-effort telemetry and never controls a data read.
package collectionusage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

type key struct{ kind, collection string }

type Usage struct {
	mu      sync.RWMutex
	ioMu    sync.Mutex
	shared  map[key]Hit
	local   map[key]Hit
	pending map[string]Hit
	store   Store
	id      string
	seq     atomic.Uint64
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
	EventID    string
}

func New() *Usage { return newUsage(nil) }

func NewWithStore(store Store) *Usage { return newUsage(store) }

func newUsage(store Store) *Usage {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		copy(raw[:], fmt.Sprintf("%016x", time.Now().UnixNano()))
	}
	return &Usage{shared: make(map[key]Hit), local: make(map[key]Hit), pending: make(map[string]Hit), store: store, id: hex.EncodeToString(raw[:])}
}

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
	u.ioMu.Lock()
	defer u.ioMu.Unlock()
	k := key{kind: kind, collection: collection}
	hit := Hit{Kind: kind, Collection: collection, LastUsed: at, Count: 1}
	if u.store == nil {
		u.mu.Lock()
		addHit(u.local, k, hit)
		u.mu.Unlock()
		return
	}
	hit.EventID = fmt.Sprintf("%s-%d", u.id, u.seq.Add(1))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	err := u.store.Record(ctx, hit)
	cancel()
	u.mu.Lock()
	if err != nil {
		u.pending[hit.EventID] = hit
	} else {
		addHit(u.shared, k, hit)
	}
	u.mu.Unlock()
}

func (u *Usage) LastUsed(kind, collection string) (time.Time, bool) {
	if u == nil {
		return time.Time{}, false
	}
	u.mu.RLock()
	defer u.mu.RUnlock()
	k := key{kind: kind, collection: collection}
	hit, ok := u.local[k]
	shared, sharedOK := u.shared[k]
	if sharedOK && (!ok || shared.LastUsed.After(hit.LastUsed)) {
		hit.LastUsed, ok = shared.LastUsed, true
	}
	for _, pending := range u.pending {
		if pending.Kind == kind && pending.Collection == collection {
			if !ok || pending.LastUsed.After(hit.LastUsed) {
				hit.LastUsed, ok = pending.LastUsed, true
			}
		}
	}
	return hit.LastUsed, ok
}

func (u *Usage) Snapshot() []Hit {
	if u == nil {
		return nil
	}
	u.mu.RLock()
	defer u.mu.RUnlock()
	merged := make(map[key]Hit, len(u.shared)+len(u.local)+len(u.pending))
	for k, hit := range u.shared {
		addHit(merged, k, hit)
	}
	for k, hit := range u.local {
		addHit(merged, k, hit)
	}
	for _, hit := range u.pending {
		addHit(merged, key{hit.Kind, hit.Collection}, hit)
	}
	out := make([]Hit, 0, len(merged))
	for k, hit := range merged {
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

// Refresh replaces the persisted snapshot and retries unpersisted events by
// their stable IDs. Process fallback observations remain separate.
func (u *Usage) Refresh(ctx context.Context) {
	if u == nil {
		return
	}
	u.ioMu.Lock()
	defer u.ioMu.Unlock()
	store := u.store
	if store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	u.mu.RLock()
	pending := make([]Hit, 0, len(u.pending))
	for _, hit := range u.pending {
		pending = append(pending, hit)
	}
	u.mu.RUnlock()
	for _, hit := range pending {
		if store.Record(ctx, hit) == nil {
			u.mu.Lock()
			delete(u.pending, hit.EventID)
			u.mu.Unlock()
		}
	}
	hits, err := store.Snapshot(ctx)
	if err != nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.shared = make(map[key]Hit, len(hits))
	for _, hit := range hits {
		addHit(u.shared, key{hit.Kind, hit.Collection}, hit)
	}
}

func addHit(dst map[key]Hit, k key, hit Hit) {
	current := dst[k]
	current.Kind, current.Collection = k.kind, k.collection
	current.Count += hit.Count
	if hit.LastUsed.After(current.LastUsed) {
		current.LastUsed = hit.LastUsed
	}
	dst[k] = current
}
