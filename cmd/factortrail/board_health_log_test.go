package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// healthLogLines decodes the JSON log lines a health check wrote.
func healthLogLines(t *testing.T, logs *bytes.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if raw == "" {
			continue
		}
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("log line %q is not JSON: %v", raw, err)
		}
		lines = append(lines, line)
	}
	return lines
}

func TestBoardDataHealthLogsTheFailedCheckOnce(t *testing.T) {
	// Synthetic DSN: the check error carries it, and the log must not.
	const dsn = "postgres://reader:synthetic@db.example.test/board"
	for _, tc := range []struct {
		name        string
		dbFailed    bool
		cacheFailed bool
		want        int
		check       string // the one logged check; empty when nothing is logged
	}{
		{"both pass", false, false, http.StatusOK, ""},
		{"postgres fails", true, false, http.StatusServiceUnavailable, "postgres"},
		{"redis fails", false, true, http.StatusServiceUnavailable, "redis"},
		// redis is not reached once postgres has failed, so postgres is the one named.
		{"both fail", true, true, http.StatusServiceUnavailable, "postgres"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(failed bool) func(context.Context) error {
				return func(context.Context) error {
					if failed {
						return errors.New(dsn)
					}
					return nil
				}
			}
			var logs bytes.Buffer
			rec := httptest.NewRecorder()
			boardDataHealth(slog.New(slog.NewJSONHandler(&logs, nil)), check(tc.dbFailed), check(tc.cacheFailed)).
				ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			if rec.Code != tc.want || rec.Body.Len() != 0 || rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("health: status %d, body length %d, cache %q", rec.Code, rec.Body.Len(), rec.Header().Get("Cache-Control"))
			}
			for _, secret := range []string{"synthetic", "db.example.test"} {
				if strings.Contains(logs.String(), secret) {
					t.Fatalf("health log holds %q: %s", secret, logs.String())
				}
			}
			lines := healthLogLines(t, &logs)
			if tc.check == "" {
				if len(lines) != 0 {
					t.Fatalf("passing request logged %d lines: %s", len(lines), logs.String())
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("failed request logged %d lines, want 1: %s", len(lines), logs.String())
			}
			line := lines[0]
			if line["msg"] != "board health check failed" || line["level"] != "WARN" {
				t.Fatalf("log line = %v, want a WARN board health check failed", line)
			}
			if line["check"] != tc.check || line["reason"] != "error" {
				t.Fatalf("log line check/reason = %v/%v, want %s/error", line["check"], line["reason"], tc.check)
			}
			checkMS, okCheck := line["check_ms"].(float64)
			totalMS, okTotal := line["total_ms"].(float64)
			if !okCheck || !okTotal || checkMS < 0 || totalMS < checkMS {
				t.Fatalf("check_ms/total_ms = %v/%v, want numbers with total >= check", line["check_ms"], line["total_ms"])
			}
			if _, leaked := line["error"]; leaked {
				t.Fatalf("log line carries an error field: %v", line)
			}
		})
	}
}

func TestBoardDataHealthReasonClientGone(t *testing.T) {
	// The request's own context is already done: the reason is client_gone,
	// tested before the budget's deadline.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fail := func(context.Context) error { return errors.New("synthetic") }
	var logs bytes.Buffer
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil).WithContext(ctx)
	boardDataHealth(slog.New(slog.NewJSONHandler(&logs, nil)), fail, fail).ServeHTTP(rec, req)
	lines := healthLogLines(t, &logs)
	if len(lines) != 1 || lines[0]["reason"] != "client_gone" || lines[0]["check"] != "postgres" {
		t.Fatalf("log = %s, want one postgres line with reason client_gone", logs.String())
	}
}

func TestBoardDataHealthReasonDeadline(t *testing.T) {
	// The check blocks until the 3 s budget is past its deadline; the request
	// itself is still live, so the reason is deadline. This takes about 3 s.
	blocked := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	pass := func(context.Context) error { return nil }
	var logs bytes.Buffer
	rec := httptest.NewRecorder()
	boardDataHealth(slog.New(slog.NewJSONHandler(&logs, nil)), blocked, pass).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	lines := healthLogLines(t, &logs)
	if len(lines) != 1 || lines[0]["reason"] != "deadline" || lines[0]["check"] != "postgres" {
		t.Fatalf("log = %s, want one postgres line with reason deadline", logs.String())
	}
	if totalMS, _ := lines[0]["total_ms"].(float64); totalMS < 3000 {
		t.Fatalf("total_ms = %v, want at least the 3000 ms budget", lines[0]["total_ms"])
	}
}
