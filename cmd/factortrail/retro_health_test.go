package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mgh3326/factortrail/internal/config"
)

func TestRetroHealthDoesNotQueryStoredChartPostgres(t *testing.T) {
	t.Setenv(config.EnvBoardPostgresDSN, "")
	t.Setenv(config.EnvAutoTraderReads, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := config.Config{
		Profile:         "retro",
		AutoTraderReads: "db",
		StoredChartDSN:  "postgres://reader:synthetic@127.0.0.1:1/board",
	}
	h, err := newHandler(ctx, cfg, slog.New(slog.DiscardHandler), nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Fatalf("healthz = %d body=%q, want 200 with no body", w.Code, w.Body.String())
	}
}
