// Package collectionusage records the most recent Factortrail read of an AT
// collection. It is best-effort telemetry and never controls a data read.
package collectionusage

import (
	"sort"
	"sync"
	"time"
)

type key struct{ kind, collection string }

type Usage struct {
	mu   sync.RWMutex
	last map[key]Hit
}

type Hit struct {
	Kind       string
	Collection string
	LastUsed   time.Time
	Count      uint64
}

func New() *Usage { return &Usage{last: make(map[key]Hit)} }

// Default is shared by the board and MCP handlers in one Factortrail process.
var Default = New()

func (u *Usage) Record(kind, collection string, at time.Time) {
	if u == nil || (kind != "board" && kind != "mcp") || collection == "" || at.IsZero() {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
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
