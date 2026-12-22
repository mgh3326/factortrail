package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/providers/boarddata"
)

func TestPreflightUsesRuntimeDSNInHTTPMode(t *testing.T) {
	var stdout, stderr bytes.Buffer
	getenv := func(name string) string {
		switch name {
		case config.EnvBoardPostgresDSN:
			return "invalid://reader:synthetic@db.example.test/board"
		case config.EnvAutoTraderReads:
			return "http"
		default:
			return ""
		}
	}
	code := run(context.Background(), []string{"preflight"}, getenv, &stdout, &stderr, nil)
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "must be a PostgreSQL URL") ||
		strings.Contains(stderr.String(), "synthetic") {
		t.Fatalf("preflight exit=%d stdout=%q stderr=%q", code, &stdout, &stderr)
	}
}

func TestRetroHealthMockSource(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dsn := "postgres://reader:synthetic@127.0.0.1:1/board"
	db, err := boarddata.OpenPostgres(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, tc := range []struct {
		name, source string
		db           *boarddata.Postgres
		status       int
	}{
		{"unset", "", nil, 200},
		{"HTTP rollback", "http", db, 200},
		// db mode reads the stored chart database for get_bars (hk 9623).
		{"DB without mock DSN", "db", nil, 503},
		{"active DB", "db", db, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useStoredChart(t, &fakeStoredChart{})
			cfg := config.Config{Profile: "retro", AutoTraderReads: tc.source, StoredChartDSN: dsn}
			h, err := newHandler(ctx, cfg, slog.New(slog.DiscardHandler), nil, nil, nil, nil, tc.db)
			if err != nil {
				t.Fatal(err)
			}
			requestCtx, cancel := context.WithCancel(ctx)
			cancel() // An active check fails without opening a database connection.
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil).WithContext(requestCtx))
			if w.Code != tc.status || w.Body.Len() != 0 || len(w.Result().Header) != 1 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("healthz = %d headers=%v body=%q, want empty %d", w.Code, w.Result().Header, w.Body.String(), tc.status)
			}
		})
	}
}

func TestMockReadHealth(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{nil, http.StatusOK},
		{errors.New("SELECT denied for meta"), http.StatusServiceUnavailable},
	} {
		w := httptest.NewRecorder()
		mockReadHealth(func(context.Context) error { return tc.err })(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if w.Code != tc.status || w.Body.Len() != 0 {
			t.Fatalf("healthz = %d %q, want empty %d", w.Code, w.Body.String(), tc.status)
		}
	}
}

func TestMockReadHealthSharesTimedOutCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		checks := make(chan struct{}, 50)
		release := make(chan struct{})
		defer close(release)
		h := mockReadHealth(func(ctx context.Context) error {
			checks <- struct{}{}
			<-release
			return nil
		})
		statuses := make(chan int, 50)
		start := time.Now()
		for range 50 {
			go func() { statuses <- mockHealthStatus(h, context.Background()) }()
		}
		synctest.Wait()
		if got := len(checks); got != 1 {
			t.Errorf("started %d checks, want 1", got)
			return
		}
		for range 50 {
			select {
			case status := <-statuses:
				if status != http.StatusServiceUnavailable {
					t.Errorf("status = %d, want 503", status)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("health did not return when its check timed out")
			}
		}
		if elapsed := time.Since(start); elapsed != 3*time.Second {
			t.Errorf("elapsed = %v, want 3s", elapsed)
		}
		if status := mockHealthStatus(h, context.Background()); status != http.StatusServiceUnavailable || len(checks) != 1 {
			t.Fatalf("health while timed-out check still owns connection = %d, checks = %d", status, len(checks))
		}
	})
}

func TestMockReadHealthCacheExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		checks := 0
		h := mockReadHealth(func(context.Context) error {
			checks++
			if checks == 2 {
				return errors.New("read failed")
			}
			return nil
		})
		for _, step := range []struct {
			wait           time.Duration
			status, checks int
		}{
			{0, 200, 1},
			{29 * time.Second, 200, 1},
			{time.Second, 503, 2},
			{29 * time.Second, 503, 2},
			{time.Second, 200, 3},
		} {
			time.Sleep(step.wait)
			if got := mockHealthStatus(h, context.Background()); got != step.status || checks != step.checks {
				t.Fatalf("after waiting %v, got status %d and %d checks, want %d and %d", step.wait, got, checks, step.status, step.checks)
			}
		}
	})
}

func mockHealthStatus(h http.HandlerFunc, ctx context.Context) int {
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest(http.MethodGet, "/healthz", nil).WithContext(ctx))
	return w.Code
}
