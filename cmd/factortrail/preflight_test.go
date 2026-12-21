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
		{"DB without mock DSN", "db", nil, 200},
		{"active DB", "db", db, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
