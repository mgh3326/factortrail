package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/criterionresults"
	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/boarddata"
)

func TestMockBackendForSelectsOnlyRetroDBWithPool(t *testing.T) {
	db := &boarddata.Postgres{}
	for name, tc := range map[string]struct {
		cfg  config.Config
		db   *boarddata.Postgres
		want bool
	}{
		"retro db with pool":      {config.Config{Profile: "retro", AutoTraderReads: "db", AutoTraderReadsExplicit: true}, db, true},
		"retro implicit db":       {config.Config{Profile: "retro", AutoTraderReads: "db"}, db, false},
		"retro http rollback":     {config.Config{Profile: "retro", AutoTraderReads: "http", AutoTraderReadsExplicit: true}, db, false},
		"retro db without pool":   {config.Config{Profile: "retro", AutoTraderReads: "db", AutoTraderReadsExplicit: true}, nil, false},
		"board db with pool":      {config.Config{Profile: config.BoardProfile, AutoTraderReads: "db", AutoTraderReadsExplicit: true}, db, false},
		"retro empty switch mode": {config.Config{Profile: "retro"}, db, false},
	} {
		t.Run(name, func(t *testing.T) {
			got := mockBackendFor(tc.cfg, tc.db)
			if (got != nil) != tc.want {
				t.Fatalf("mockBackendFor = %v, want selected=%v", got, tc.want)
			}
			if tc.want && got != tc.db {
				t.Fatalf("mockBackendFor = %T, want the shared PostgreSQL reader", got)
			}
		})
	}
}

func TestOpenBoardReadersRetroAndBoardStartup(t *testing.T) {
	valid := "postgres://reader:synthetic@db.example.test/board"
	cfg := config.Config{Profile: "retro", AutoTraderReads: "http", BoardData: config.BoardData{PostgresDSN: "invalid://reader:synthetic@db.example.test/board"}}
	healthFn, closeReaders, db, err := openBoardReadersForTest(t, cfg)
	if err != nil || db != nil {
		closeReaders()
		t.Fatalf("retro http rollback opened/validated the pool: db=%v err=%v", db, err)
	}
	rec := httptest.NewRecorder()
	healthFn(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("retro http rollback health = %d, want 200", rec.Code)
	}

	cfg = config.Config{Profile: "retro", AutoTraderReads: "db", AutoTraderReadsExplicit: true}
	healthFn, closeReaders, db, err = openBoardReadersForTest(t, cfg)
	if err != nil || db != nil {
		t.Fatalf("retro db without DSN = db:%v err:%v, want HTTP fallback", db, err)
	}

	cfg = config.Config{Profile: "retro", AutoTraderReads: "db", BoardData: config.BoardData{PostgresDSN: valid}}
	healthFn, closeReaders, db, err = openBoardReadersForTest(t, cfg)
	if err != nil || db != nil {
		closeReaders()
		t.Fatalf("retro implicit db default opened pool = db:%v err:%v, want HTTP fallback", db, err)
	}

	cfg = config.Config{Profile: "retro", AutoTraderReads: "db", AutoTraderReadsExplicit: true, BoardData: config.BoardData{PostgresDSN: valid}}
	healthFn, closeReaders, db, err = openBoardReadersForTest(t, cfg)
	if err != nil || db == nil {
		closeReaders()
		t.Fatalf("retro db with DSN = db:%v err:%v, want pool", db, err)
	}
	rec = httptest.NewRecorder()
	healthFn(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		closeReaders()
		t.Fatalf("retro db health = %d, want static 200 without a grant probe", rec.Code)
	}
	closeReaders()

	boardCfg := config.Config{
		Profile:         config.BoardProfile,
		AutoTraderReads: "db",
		BoardData:       config.BoardData{PostgresDSN: valid},
		PredictionsDSN:  "postgres://writer:synthetic@db.example.test/predictions",
	}
	_, closeReaders, boardDB, err := openBoardReadersForTest(t, boardCfg)
	if err == nil {
		defer closeReaders()
	}
	if err != nil || boardDB == nil {
		t.Fatalf("board db startup = db:%v err:%v, want pool without a mock grant probe", boardDB, err)
	}
}

// An unset FACTORTRAIL_AUTOTRADER_READS still resolves to db for board direct
// reads when the shared DSN is set, but retro mock tools must stay on AT HTTP
// until activation is explicit; otherwise a rollout without the hk 9610 grants
// silently moves both mock tools to source.* unknowns.
func TestRetroImplicitAutoTraderReadsDoesNotActivateMockDB(t *testing.T) {
	env := envMap(config.EnvBoardPostgresDSN + "=postgres://reader:synthetic@db.example.test/board")
	cfg, err := config.Load([]string{"--dev", "--profile", "retro"}, env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AutoTraderReads != "db" {
		t.Fatalf("default mode = %q, want db for shared DSN resolution", cfg.AutoTraderReads)
	}
	_, closeReaders, db, err := openBoardReadersForTest(t, cfg)
	if err != nil || db != nil {
		closeReaders()
		t.Fatalf("implicit mode opened pool = db:%v err:%v, want AT HTTP fallback", db, err)
	}
	closeReaders()
	if got := mockBackendFor(cfg, &boarddata.Postgres{}); got != nil {
		t.Fatalf("implicit mode selected DB mock backend %T", got)
	}

	explicit, err := config.Load([]string{"--dev", "--profile", "retro"},
		envMap(config.EnvBoardPostgresDSN+"=postgres://reader:synthetic@db.example.test/board", config.EnvAutoTraderReads+"=db"))
	if err != nil {
		t.Fatal(err)
	}
	_, closeReaders, db, err = openBoardReadersForTest(t, explicit)
	if err != nil || db == nil {
		closeReaders()
		t.Fatalf("explicit db mode = db:%v err:%v, want pool", db, err)
	}
	closeReaders()
	if got := mockBackendFor(explicit, &boarddata.Postgres{}); got == nil {
		t.Fatal("explicit db mode did not select the DB mock backend")
	}
}

func TestPreflightMockReadsUsesRuntimeGrantCheck(t *testing.T) {
	original := verifyMockReads
	t.Cleanup(func() { verifyMockReads = original })
	calls := 0
	verifyMockReads = func(context.Context, *boarddata.Postgres) error {
		calls++
		return errors.New("missing SELECT on review tables")
	}
	dsn := config.BoardData{PostgresDSN: "postgres://reader:synthetic@db.example.test/board"}
	active := []config.Config{
		{Profile: "retro", AutoTraderReads: "db", AutoTraderReadsExplicit: true, BoardData: dsn},
		{Profile: "retro", AutoTraderReads: "db", BoardData: dsn},
		{Profile: "retro", AutoTraderReads: "http", AutoTraderReadsExplicit: true, BoardData: dsn},
	}
	for _, cfg := range active {
		if err := preflightMockReads(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "missing SELECT") {
			t.Fatalf("preflight error for %+v = %v, want missing SELECT", cfg, err)
		}
	}
	if calls != len(active) {
		t.Fatalf("preflight grant checks = %d, want %d", calls, len(active))
	}
	inactive := []config.Config{
		{Profile: "retro", AutoTraderReads: "db", AutoTraderReadsExplicit: true},
		{Profile: "retro", AutoTraderReads: "http", AutoTraderReadsExplicit: true},
		{Profile: config.BoardProfile, AutoTraderReads: "db", AutoTraderReadsExplicit: true, BoardData: dsn},
	}
	for _, cfg := range inactive {
		if err := preflightMockReads(context.Background(), cfg); err != nil {
			t.Fatalf("inactive preflight %+v = %v, want nil", cfg, err)
		}
	}
	if calls != len(active) {
		t.Fatalf("inactive preflight ran the grant check: calls=%d", calls)
	}
}

func TestPreflightCommandFailsOnMissingGrantsAndPassesWhenGranted(t *testing.T) {
	original := verifyMockReads
	t.Cleanup(func() { verifyMockReads = original })
	verifyMockReads = func(context.Context, *boarddata.Postgres) error {
		return errors.New("missing SELECT on review tables")
	}
	env := envMap(
		config.EnvAutoTraderReads+"=db",
		config.EnvBoardPostgresDSN+"=postgres://reader:synthetic@db.example.test/board",
	)
	var out, errb strings.Builder
	code := run(context.Background(), []string{"preflight", "--dev", "--profile", "retro"}, env, &out, &errb, nil)
	if code != 2 || !strings.Contains(errb.String(), "preflight failed") || !strings.Contains(errb.String(), "missing SELECT") {
		t.Fatalf("preflight missing grant = code %d stdout %q stderr %q", code, out.String(), errb.String())
	}

	verifyMockReads = func(context.Context, *boarddata.Postgres) error { return nil }
	out.Reset()
	errb.Reset()
	code = run(context.Background(), []string{"preflight", "--dev", "--profile", "retro"}, env, &out, &errb, nil)
	if code != 0 || !strings.Contains(out.String(), "preflight ok") {
		t.Fatalf("preflight granted = code %d stdout %q stderr %q", code, out.String(), errb.String())
	}
}

// Running preflight with the pre-activation service environment (switch unset
// or http) must still verify the retro DSN login grants before the operator
// sets FACTORTRAIL_AUTOTRADER_READS=db.
func TestPreflightCommandChecksBeforeSwitchActivation(t *testing.T) {
	original := verifyMockReads
	t.Cleanup(func() { verifyMockReads = original })
	calls := 0
	verifyMockReads = func(context.Context, *boarddata.Postgres) error {
		calls++
		return errors.New("missing SELECT on review tables")
	}
	for _, env := range []func(string) string{
		envMap(config.EnvBoardPostgresDSN + "=postgres://reader:synthetic@db.example.test/board"),
		envMap(config.EnvBoardPostgresDSN+"=postgres://reader:synthetic@db.example.test/board", config.EnvAutoTraderReads+"=http"),
	} {
		var out, errb strings.Builder
		code := run(context.Background(), []string{"preflight", "--dev", "--profile", "retro"}, env, &out, &errb, nil)
		if code != 2 || !strings.Contains(errb.String(), "preflight failed") || !strings.Contains(errb.String(), "missing SELECT") {
			t.Fatalf("pre-activation preflight = code %d stdout %q stderr %q", code, out.String(), errb.String())
		}
	}
	if calls != 2 {
		t.Fatalf("pre-activation grant checks = %d, want 2", calls)
	}
}

func TestRetroHealthUsesStaticHealth(t *testing.T) {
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
	if rec.Code != http.StatusOK {
		t.Fatalf("retro /healthz status = %d, want the base static 200", rec.Code)
	}
}

func TestRetroExplicitDBWithoutDSNFallsBackToHTTP(t *testing.T) {
	cfg := config.Config{Profile: "retro", AutoTraderReads: "db", AutoTraderReadsExplicit: true}
	h, err := newHandler(context.Background(), cfg, slog.New(slog.DiscardHandler),
		observe.NewMetrics(), nil, health, nil)
	if err != nil || h == nil {
		t.Fatalf("retro db without DSN = %v, %v; want HTTP fallback without refusal", h, err)
	}
}

func TestRetroDBModeDoesNotCheckBoardBarlabReader(t *testing.T) {
	cfg := config.Config{
		Profile:                 "retro",
		AutoTraderReads:         "db",
		AutoTraderReadsExplicit: true,
		BoardData:               config.BoardData{PostgresDSN: "postgres://reader:synthetic@db.example.test/board"},
	}
	// A zero-value Postgres would make barlab.NewReader(...).Check panic or
	// fail; the retro profile must not touch the barlab reader at all.
	h, err := newHandler(context.Background(), cfg, slog.New(slog.DiscardHandler),
		observe.NewMetrics(), nil, health, &boarddata.Postgres{})
	if err != nil || h == nil {
		t.Fatalf("retro db handler = %v, %v", h, err)
	}
}

func TestCriterionResultsStayOnATHTTPWhenDBMockFails(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"as_of":"2026-12-21T00:00:00Z","data_as_of":null,"timezone":"KST","total":0,"truncated":false,"limit":100,"cursor":null,"next_cursor":null,"unknowns":[],"data":[]}`)
	}))
	defer upstream.Close()
	token := filepath.Join(t.TempDir(), "retro-token")
	if err := os.WriteFile(token, []byte("synthetic-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	original := criterionMockSource
	t.Cleanup(func() { criterionMockSource = original })
	var captured []criterionresults.MockSource
	criterionMockSource = func(source criterionresults.MockSource) criterionresults.MockSource {
		captured = append(captured, source)
		return source
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dsn := config.BoardData{PostgresDSN: "postgres://reader:synthetic@db.example.test/board"}
	retroCfg := config.Config{
		Profile:                 "retro",
		AutoTraderReads:         "db",
		AutoTraderReadsExplicit: true,
		BoardData:               dsn,
		PredictionsDSN:          predictionsDSN,
		Upstream:                config.Upstream{BaseURL: upstream.URL, TokenFile: token},
	}
	h, err := newHandler(ctx, retroCfg, slog.New(slog.DiscardHandler), observe.NewMetrics(), nil, health, &boarddata.Postgres{})
	if err != nil || h == nil {
		t.Fatalf("retro handler = %v, %v", h, err)
	}
	if len(captured) != 1 {
		t.Fatalf("criterion mock sources captured = %d, want 1", len(captured))
	}
	if _, isDB := captured[0].(*boarddata.Postgres); isDB {
		t.Fatal("retro criterion_results received the DB mock source")
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var fetched atomic.Int32
	defaultTransport := http.DefaultTransport
	http.DefaultTransport = keysOnly{keys: stubJWKS{&key.PublicKey}, fetched: &fetched}
	boardCfg := config.Config{
		Profile:          config.BoardProfile,
		AutoTraderReads:  "db",
		BoardData:        dsn,
		PredictionsDSN:   predictionsDSN,
		ScoringBaseURL:   "http://127.0.0.1:1",
		ScoringReadToken: "synthetic-scoring",
		Upstream:         config.Upstream{BaseURL: upstream.URL, TokenFile: token},
		Access:           config.Access{TeamDomain: testTeam, AUD: testAUD, AllowedEmails: []string{testMail}},
	}
	errs, err := observe.NewErrors(observe.SentryOptions{})
	if err != nil {
		http.DefaultTransport = defaultTransport
		t.Fatal(err)
	}
	boardDB, err := boarddata.OpenPostgres(ctx, dsn.PostgresDSN)
	if err != nil {
		http.DefaultTransport = defaultTransport
		t.Fatal(err)
	}
	defer boardDB.Close()
	boardHandler, err := newBoardHandler(ctx, boardCfg, slog.New(slog.DiscardHandler), observe.NewMetrics(), errs, health, boardDB, nil)
	http.DefaultTransport = defaultTransport
	if err != nil || boardHandler == nil {
		t.Fatalf("board handler = %v, %v", boardHandler, err)
	}
	if len(captured) != 2 {
		t.Fatalf("criterion mock sources captured = %d, want 2", len(captured))
	}
	if _, isDB := captured[1].(*boarddata.Postgres); isDB {
		t.Fatal("board criterion_results received the DB mock source")
	}
	limit := 100
	for i, source := range captured {
		if _, err := source.MockRoundTrips(ctx, &autotrader.MockRoundTripsParams{Limit: &limit}); err != nil {
			t.Fatalf("criterion mock source %d did not reach AT HTTP: %v", i, err)
		}
	}
	if hits.Load() < 2 {
		t.Fatalf("AT HTTP upstream hits = %d, want both criterion readers to call it", hits.Load())
	}
}

func openBoardReadersForTest(t *testing.T, cfg config.Config) (http.HandlerFunc, func(), *boarddata.Postgres, error) {
	t.Helper()
	return openBoardReaders(context.Background(), cfg)
}
