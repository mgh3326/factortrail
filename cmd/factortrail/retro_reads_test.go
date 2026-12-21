package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/boarddata"
)

func TestRetroReadsUsesDBReaderWhenConfigured(t *testing.T) {
	// Validation runs before the pool is touched, so an empty Reader selects
	// the DB path and the old upstream is not called.
	upstream := &failingRetro{}
	wrapped := &retroReads{upstream: upstream, db: &boarddata.Postgres{}}
	_, err := wrapped.MockRoundTrips(context.Background(), &autotrader.MockRoundTripsParams{Limit: new(0)})
	var callErr *autotrader.CallError
	if !errors.As(err, &callErr) || callErr.Code != autotrader.ErrorCodeValidationError {
		t.Fatalf("db path error = %v, want validation_error from the DB reader", err)
	}
	if upstream.called {
		t.Fatal("DB path fell through to the HTTP upstream")
	}
}

func TestRetroReadsFallsBackToHTTPSwitch(t *testing.T) {
	wrapped := &retroReads{upstream: &failingRetro{}}
	_, err := wrapped.MockRoundTrips(context.Background(), &autotrader.MockRoundTripsParams{Limit: new(0)})
	if err == nil || !strings.Contains(err.Error(), "http path") {
		t.Fatalf("http path error = %v, want the upstream call", err)
	}
}

type failingRetro struct {
	called bool
}

func (f *failingRetro) fail() (autotrader.Result, error) {
	f.called = true
	return nil, errors.New("http path was called")
}

func (f *failingRetro) RetroDay(context.Context, *autotrader.RetroDayParams) (autotrader.Result, error) {
	return f.fail()
}
func (f *failingRetro) RetroSymbol(context.Context, *autotrader.RetroSymbolParams) (autotrader.Result, error) {
	return f.fail()
}
func (f *failingRetro) RetroFunnel(context.Context, *autotrader.RetroFunnelParams) (autotrader.Result, error) {
	return f.fail()
}
func (f *failingRetro) RetroScoreboard(context.Context, *autotrader.RetroScoreboardParams) (autotrader.Result, error) {
	return f.fail()
}
func (f *failingRetro) RetroPositions(context.Context, *autotrader.RetroPositionsParams) (autotrader.Result, error) {
	return f.fail()
}
func (f *failingRetro) MockExperiments(context.Context, *autotrader.MockExperimentsParams) (autotrader.Result, error) {
	return f.fail()
}
func (f *failingRetro) MockRoundTrips(context.Context, *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
	return f.fail()
}
func (f *failingRetro) GetBars(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error) {
	return f.fail()
}
func (f *failingRetro) DataGaps(context.Context, *autotrader.DataGapsParams) (autotrader.Result, error) {
	return f.fail()
}
func (f *failingRetro) RetroTrades(context.Context, *autotrader.RetroTradesParams) (autotrader.Result, error) {
	return f.fail()
}
func (f *failingRetro) RetroDecisions(context.Context, *autotrader.RetroDecisionsParams) (autotrader.Result, error) {
	return f.fail()
}
func (f *failingRetro) RetroTimeline(context.Context, *autotrader.RetroTimelineParams) (autotrader.Result, error) {
	return f.fail()
}
