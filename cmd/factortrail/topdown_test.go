package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/config"
)

// The top-down tools reach the served MCP handler with the configured operator
// address, and only when there is exactly one. No database is reached: listing
// tools reads nothing.
func TestTopDownToolsFollowTheOperatorSetting(t *testing.T) {
	for _, tc := range []struct {
		emails []string
		listed bool
	}{
		{[]string{"op@example.com"}, true},
		{[]string{"op@example.com", "other@example.com"}, false},
		{nil, false},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		cfg := config.Config{Profile: "retro", PredictionsDSN: predictionsDSN}
		cfg.Access.AllowedEmails = tc.emails
		h, err := newHandler(ctx, cfg, slog.New(slog.DiscardHandler), nil, nil, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/mcp",
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		cancel()
		for _, name := range []string{"chart_practice_topdown_record", "chart_practice_topdown_list", "chart_practice_review"} {
			if got := strings.Contains(w.Body.String(), `"`+name+`"`); got != tc.listed {
				t.Errorf("%d addresses: %s listed = %v (status %d)", len(tc.emails), name, got, w.Code)
			}
		}
	}
}
