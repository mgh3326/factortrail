package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/observe"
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

func TestRetroHTTPRollbackSkipsBrokenPostgresDSN(t *testing.T) {
	cfg := config.Config{
		Profile:         "retro",
		AutoTraderReads: "http",
		BoardData:       config.BoardData{PostgresDSN: "invalid://reader:synthetic@db.example.test/board"},
	}
	closeReaders, db, err := openBoardReadersForTest(t, cfg)
	if err == nil {
		defer closeReaders()
	}
	if err != nil || db != nil {
		t.Fatalf("retro http rollback opened/validated the pool: db=%v err=%v", db, err)
	}
}

func TestRetroDBModeVerifiesReviewTableGrants(t *testing.T) {
	original := verifyMockReads
	t.Cleanup(func() { verifyMockReads = original })
	verifyMockReads = func(context.Context, *boarddata.Postgres) error {
		return errors.New("missing SELECT on review tables")
	}
	cfg := config.Config{
		Profile:         "retro",
		AutoTraderReads: "db",
		BoardData:       config.BoardData{PostgresDSN: "postgres://reader:synthetic@db.example.test/board"},
	}
	closeReaders, db, err := openBoardReadersForTest(t, cfg)
	if err == nil {
		defer closeReaders()
	}
	if err == nil || db != nil || !strings.Contains(err.Error(), "missing SELECT") {
		t.Fatalf("db rollout check = db:%v err:%v, want grant failure", db, err)
	}
}

func TestBoardWithoutCriterionResultsSkipsMockGrantProbe(t *testing.T) {
	original := verifyMockReads
	t.Cleanup(func() { verifyMockReads = original })
	verifyMockReads = func(context.Context, *boarddata.Postgres) error {
		return errors.New("should not probe board without criterion results")
	}
	cfg := config.Config{
		Profile:         config.BoardProfile,
		AutoTraderReads: "db",
		BoardData:       config.BoardData{PostgresDSN: "postgres://reader:synthetic@db.example.test/board"},
	}
	closeReaders, db, err := openBoardReadersForTest(t, cfg)
	if err != nil || db == nil {
		t.Fatalf("board without predictions = db:%v err:%v, want startup without mock probe", db, err)
	}
	closeReaders()

	cfg.PredictionsDSN = "postgres://writer:synthetic@db.example.test/predictions"
	closeReaders, db, err = openBoardReadersForTest(t, cfg)
	if err == nil {
		closeReaders()
	}
	if err == nil || db != nil || !strings.Contains(err.Error(), "should not probe") {
		t.Fatalf("board with criterion results = db:%v err:%v, want mock probe failure", db, err)
	}
}

func openBoardReadersForTest(t *testing.T, cfg config.Config) (func(), *boarddata.Postgres, error) {
	t.Helper()
	_, closeReaders, db, err := openBoardReaders(context.Background(), cfg)
	return closeReaders, db, err
}

func TestRetroExplicitDBWithoutDSNFallsBackToHTTP(t *testing.T) {
	cfg := config.Config{Profile: "retro", AutoTraderReads: "db"}
	h, err := newHandler(context.Background(), cfg, slog.New(slog.DiscardHandler),
		observe.NewMetrics(), nil, health, nil)
	if err != nil || h == nil {
		t.Fatalf("retro db without DSN = %v, %v; want HTTP fallback without refusal", h, err)
	}
}

func TestRetroDBModeDoesNotCheckBoardBarlabReader(t *testing.T) {
	cfg := config.Config{
		Profile:         "retro",
		AutoTraderReads: "db",
		BoardData:       config.BoardData{PostgresDSN: "postgres://reader:synthetic@db.example.test/board"},
	}
	// A zero-value Postgres would make barlab.NewReader(...).Check panic or
	// fail; the retro profile must not touch the barlab reader at all.
	h, err := newHandler(context.Background(), cfg, slog.New(slog.DiscardHandler),
		observe.NewMetrics(), nil, health, &boarddata.Postgres{})
	if err != nil || h == nil {
		t.Fatalf("retro db handler = %v, %v", h, err)
	}
}

func TestRetroHealthUsesBoardDataProbe(t *testing.T) {
	failing := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	cfg := config.Config{Profile: "retro"}
	h, err := newHandler(context.Background(), cfg, slog.New(slog.DiscardHandler),
		observe.NewMetrics(), nil, failing, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("retro /healthz status = %d, want the board data probe status 503", rec.Code)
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
