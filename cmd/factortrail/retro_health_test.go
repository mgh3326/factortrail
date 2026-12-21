package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type probeFunc func(context.Context) error

func (f probeFunc) CheckGetBars(ctx context.Context) error { return f(ctx) }

type storedReaderStub struct{}

func (storedReaderStub) GetBars(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error) {
	return autotrader.Result{}, nil
}

type cutoffProbe struct {
	calls int
	err   error
}

func (p *cutoffProbe) CheckGetBarsCutoff(context.Context) error {
	p.calls++
	return p.err
}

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

func TestSelectCutoffReaderFallsBackToProviderOnFailedCapabilityProbe(t *testing.T) {
	direct := storedReaderStub{}
	provider := &storedReaderStub{}
	ctx := context.Background()

	if got := selectCutoffReader(ctx, nil, provider, direct); got != provider {
		t.Fatalf("no capability: got %v, want provider", got)
	}
	if got := selectCutoffReader(ctx, &cutoffProbe{err: errors.New("missing join")}, provider, direct); got != provider {
		t.Fatalf("failed probe: got %v, want provider", got)
	}
	probe := &cutoffProbe{}
	if got := selectCutoffReader(ctx, probe, provider, direct); got != direct || probe.calls != 1 {
		t.Fatalf("passed probe: got %v calls=%d, want direct", got, probe.calls)
	}
	if got := selectCutoffReader(ctx, &cutoffProbe{err: errors.New("missing join")}, nil, direct); got != direct {
		t.Fatalf("no provider: got %v, want direct", got)
	}
}
