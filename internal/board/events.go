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

type runNotice struct {
	Market   string    `json:"market"`
	Session  string    `json:"session"`
	ID       string    `json:"run_id"`
	StoredAt time.Time `json:"stored_at"`
}

// active and each stream's subscribers are guarded by mu. Each subscriber
// retains at most the newest pending notice, so slow clients never stall AT.
type runStreams struct {
	source              Source
	interval, heartbeat time.Duration
	mu                  sync.Mutex
	active              map[string]*marketStream
}

type marketStream struct {
	cancel      context.CancelFunc
	subscribers map[chan runNotice]struct{}
	latest      runNotice
}

func (s *runStreams) subscribe(market string) (<-chan runNotice, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stream := s.active[market]
	if stream == nil {
		ctx, cancel := context.WithCancel(context.Background())
		stream = &marketStream{cancel: cancel, subscribers: make(map[chan runNotice]struct{})}
		s.active[market] = stream
		go s.poll(ctx, market, stream)
	}
	out := make(chan runNotice, 1)
	stream.subscribers[out] = struct{}{}
	if stream.latest.ID != "" {
		out <- stream.latest
	}
	return out, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, subscribed := stream.subscribers[out]; !subscribed {
			return
		}
		delete(stream.subscribers, out)
		if len(stream.subscribers) == 0 {
			delete(s.active, market)
			stream.cancel()
		}
	}
}

func (s *runStreams) poll(ctx context.Context, market string, stream *marketStream) {
	tick := time.NewTicker(s.interval)
	defer tick.Stop()
	var lastID string
	for ctx.Err() == nil {
		runs, err := s.source.LatestRun(ctx, market)
		if err == nil && len(runs) > 0 && !strings.EqualFold(runs[0].ID, lastID) {
			run := runs[0]
			lastID = run.ID
			notice := runNotice{run.Market, run.Session, run.ID, run.StoredAt}
			s.mu.Lock()
			stream.latest = notice
			for out := range stream.subscribers {
				select {
				case <-out:
				default:
				}
				out <- notice
			}
			s.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *runStreams) serve(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	market := query.Get("market")
	if err != nil || !autotrader.ValidMarket(market) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	if r.Method == http.MethodHead {
		return
	}
	response := http.NewResponseController(w)
	ctx := r.Context()
	send := func(frame string) bool {
		// Bound writes to a stalled socket without imposing a lifetime on
		// healthy streams. Unwrap lets this reach the underlying connection.
		if ctx.Err() != nil {
			return false
		}
		deadline := time.Now().Add(5 * time.Second)
		if expires, ok := ctx.Deadline(); ok && expires.Before(deadline) {
			if !time.Now().Before(expires) {
				return false
			}
			deadline = expires
		}
		_ = response.SetWriteDeadline(deadline)
		_, err := fmt.Fprint(w, frame)
		return err == nil && response.Flush() == nil
	}
	if !send(": connected\n\n") {
		return
	}

	notices, unsubscribe := s.subscribe(market)
	defer unsubscribe()
	tick := time.NewTicker(s.heartbeat)
	defer tick.Stop()
	lastID := r.Header.Get("Last-Event-ID")
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !send(": heartbeat\n\n") {
				return
			}
		case notice := <-notices:
			if strings.EqualFold(notice.ID, lastID) {
				continue
			}
			data, err := json.Marshal(notice)
			if err != nil || !send(fmt.Sprintf("id: %s\nevent: new_run\ndata: %s\n\n", notice.ID, data)) {
				return
			}
			lastID = notice.ID
		}
	}
}

// runNotice serves the small latest-status fragment used on connection and
// during fallback polling. It neither fetches nor renders candidate rows.
func (s server) runNotice(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	market := query.Get("market")
	if err != nil || !autotrader.ValidMarket(market) {
		http.NotFound(w, r)
		return
	}
	runs, err := s.source.LatestRun(r.Context(), market)
	if err != nil {
		s.upstreamError(w, r, err, "최신 회차를 확인할 수 없습니다.")
		return
	}
	var id string
	if len(runs) > 0 {
		id = runs[0].ID
	}
	s.render(w, r, "run-id", id, http.StatusOK)
}
