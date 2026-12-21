package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type probeFunc func(context.Context) error

func (f probeFunc) CheckGetBars(ctx context.Context) error { return f(ctx) }

func TestRetroDBHealthReportsReadiness(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{"ready", nil, http.StatusOK},
		{"unreadable", errors.New("permission denied"), http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := retroDBHealth(probeFunc(func(context.Context) error { return tc.err }))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			if w.Code != tc.want || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("healthz = %d body=%q cache=%q, want %d empty no-store", w.Code, w.Body.String(), w.Header().Get("Cache-Control"), tc.want)
			}
		})
	}
}
