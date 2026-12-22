package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/providers/boarddata"
)

func preflight(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	const usage = "usage: factortrail preflight (needs " + config.EnvBoardPostgresDSN + ")"
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, usage)
		return 0
	}
	dsn := strings.TrimSpace(getenv(config.EnvBoardPostgresDSN))
	if len(args) != 0 || dsn == "" {
		fmt.Fprintln(stderr, usage)
		return 2
	}

	db, err := boarddata.OpenPostgres(ctx, dsn)
	if err != nil {
		fmt.Fprintf(stderr, "factortrail: preflight: %v\n", err)
		return 2
	}
	defer db.Close()
	if err := db.CheckMockReads(ctx); err != nil {
		fmt.Fprintf(stderr, "factortrail: preflight: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "preflight ok")
	return 0
}

const (
	mockReadHealthTTL     = 30 * time.Second
	mockReadHealthTimeout = 3 * time.Second
)

type mockReadHealthResult struct {
	healthy   bool
	expiresAt time.Time
}

type mockReadHealthFlight struct {
	done   chan struct{}
	ctx    context.Context
	result mockReadHealthResult
}

// allReadChecks runs the database read checks side by side, so each keeps its
// own bound inside the one shared health deadline.
func allReadChecks(checks []func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		errs := make([]error, len(checks))
		var wg sync.WaitGroup
		for i, check := range checks {
			wg.Go(func() { errs[i] = check(ctx) })
		}
		wg.Wait()
		return errors.Join(errs...)
	}
}

// mockReadHealth serves /healthz from one cached, bounded database read check:
// the retro mock reads and, in db mode, the stored-chart get_bars reads.
func mockReadHealth(check func(context.Context) error) http.HandlerFunc {
	var mu sync.Mutex
	var cached mockReadHealthResult
	var active *mockReadHealthFlight

	isHealthy := func(requestCtx context.Context) bool {
		if requestCtx.Err() != nil {
			return false
		}

		mu.Lock()
		if time.Now().Before(cached.expiresAt) {
			healthy := cached.healthy
			mu.Unlock()
			return healthy
		}
		if active == nil {
			// A single request disconnecting must not cancel the shared check.
			ctx, cancel := context.WithTimeout(context.Background(), mockReadHealthTimeout)
			flight := &mockReadHealthFlight{done: make(chan struct{}), ctx: ctx}
			active = flight
			go func() {
				defer cancel()
				err := check(ctx)
				completed := time.Now()
				deadline, _ := ctx.Deadline()
				inTime := completed.Before(deadline)
				if !inTime {
					completed = deadline
				}
				mu.Lock()
				flight.result = mockReadHealthResult{
					healthy:   err == nil && inTime,
					expiresAt: completed.Add(mockReadHealthTTL),
				}
				cached = flight.result
				active = nil
				close(flight.done)
				mu.Unlock()
			}()
		}
		flight := active
		mu.Unlock()

		select {
		case <-requestCtx.Done():
			return false
		case <-flight.ctx.Done():
		case <-flight.done:
		}
		// Keep the slot until the check actually returns, even after its deadline.
		select {
		case <-flight.done:
			return flight.result.healthy && time.Now().Before(flight.result.expiresAt)
		default:
			return false
		}
	}

	return func(w http.ResponseWriter, r *http.Request) {
		if !isHealthy(r.Context()) {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		health(w, r)
	}
}
