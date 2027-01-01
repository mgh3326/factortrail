package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/golang-jwt/jwt/v5"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/collectionusage"
	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/boarddata"
)

// capturedEvents is the fake exporter: a Sentry transport that keeps what
// would have been sent.
type capturedEvents struct {
	mu  sync.Mutex
	evs []*sentry.Event
}

type emptyScoringSource struct{}

func (emptyScoringSource) LatestRun(context.Context, string) ([]autotrader.ScoringRunSummary, error) {
	return nil, nil
}
func (emptyScoringSource) Runs(context.Context, string) ([]autotrader.ScoringRunSummary, error) {
	return nil, nil
}
func (emptyScoringSource) Run(context.Context, string, string) (autotrader.ScoringRun, error) {
	return autotrader.ScoringRun{}, nil
}
func (emptyScoringSource) Symbol(context.Context, string, string, string) (autotrader.ScoringRun, error) {
	return autotrader.ScoringRun{}, nil
}

type failedScoringSource struct{}

func (failedScoringSource) LatestRun(context.Context, string) ([]autotrader.ScoringRunSummary, error) {
	return nil, fmt.Errorf("offline")
}
func (failedScoringSource) Runs(context.Context, string) ([]autotrader.ScoringRunSummary, error) {
	return nil, fmt.Errorf("offline")
}
func (failedScoringSource) Run(context.Context, string, string) (autotrader.ScoringRun, error) {
	return autotrader.ScoringRun{}, fmt.Errorf("offline")
}
func (failedScoringSource) Symbol(context.Context, string, string, string) (autotrader.ScoringRun, error) {
	return autotrader.ScoringRun{}, fmt.Errorf("offline")
}

func TestObservedScoringRecordsBoardConsumerHit(t *testing.T) {
	usage := collectionusage.New()
	if _, err := (observedScoring{next: emptyScoringSource{}, usage: usage}).LatestRun(context.Background(), "kr"); err != nil {
		t.Fatal(err)
	}
	if _, ok := usage.LastUsed("board", "review.candidate_scoring_runs"); !ok {
		t.Fatal("board scoring read did not update the consumer counter")
	}
}

func TestObservedScoringDoesNotRecordFailedRead(t *testing.T) {
	usage := collectionusage.New()
	if _, err := (observedScoring{next: failedScoringSource{}, usage: usage}).LatestRun(context.Background(), "kr"); err == nil {
		t.Fatal("scoring read unexpectedly succeeded")
	}
	if _, ok := usage.LastUsed("board", "review.candidate_scoring_runs"); ok {
		t.Fatal("failed scoring read was recorded as a successful collection hit")
	}
}

func TestMCPReadCollectionsMapsATTables(t *testing.T) {
	tests := []struct {
		tool string
		args map[string]any
		want string
	}{
		{"get_bars", map[string]any{"market": "kr", "tf": "1m"}, "public.kr_candles_1m"},
		{"get_bars", map[string]any{"market": "us", "tf": "1m"}, "public.us_candles_1m"},
		{"get_bars", map[string]any{"market": "us", "tf": "1d"}, "public.us_candles_1d"},
		{"get_bars", map[string]any{"market": "crypto", "tf": "1m"}, "public.crypto_candles_1m"},
		{"latest_symbol", map[string]any{"market": "kr"}, "public.kr_candles_1m"},
		{"latest_symbol", map[string]any{"market": "us"}, "public.us_candles_1m"},
		{"retro_symbol_minutes", map[string]any{"market": "us"}, "public.us_candles_1m"},
		{"get_bars", map[string]any{"market": "kr", "tf": "5m"}, ""},
		{"get_bars", map[string]any{"market": "kr", "tf": "60m"}, ""},
		{"get_bars", map[string]any{"market": "kr", "tf": "bad"}, ""},
	}
	for _, tt := range tests {
		got := mcpReadCollections(tt.tool, tt.args)
		if tt.want == "" && len(got) == 0 {
			continue
		}
		if len(got) != 1 || got[0] != tt.want {
			t.Errorf("mcpReadCollections(%q, %v) = %v, want %q", tt.tool, tt.args, got, tt.want)
		}
	}
}

func (c *capturedEvents) Flush(time.Duration) bool       { return true }
func (c *capturedEvents) Configure(sentry.ClientOptions) {}
func (c *capturedEvents) Close()                         {}
func (c *capturedEvents) SendEvent(ev *sentry.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.evs = append(c.evs, ev)
}

func (c *capturedEvents) transactions() []*sentry.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*sentry.Event
	for _, ev := range c.evs {
		if ev.Type == "transaction" {
			out = append(out, ev)
		}
	}
	return out
}

func spanOps(ev *sentry.Event) map[string]*sentry.Span {
	out := map[string]*sentry.Span{}
	for _, s := range ev.Spans {
		out[s.Op] = s
	}
	return out
}

// A cold board request through the real handler stack is one transaction
// with auth, scoring and render spans. The background refresh has its own
// transaction, and a rejected request has the auth span only.
func TestBoardRequestTransactionCarriesAuthScoringAndRender(t *testing.T) {
	ids := make(chan string, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ids <- r.Header.Get(autotrader.RequestIDHeader)
		fmt.Fprint(w, `{"runs":[],"next_offset":null}`)
	}))
	defer upstream.Close()
	source, err := autotrader.NewScoring(upstream.URL, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := auth.NewVerifier(auth.Config{
		TeamDomain: testTeam, AUD: testAUD, AllowedEmails: []string{testMail},
		HTTPClient: &http.Client{Transport: stubJWKS{&key.PublicKey}},
	})
	if err != nil {
		t.Fatal(err)
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": "https://" + testTeam, "aud": testAUD, "email": testMail, "exp": time.Now().Add(time.Hour).Unix(),
	})
	token.Header["kid"] = "k1"
	assertion, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}

	sink := &capturedEvents{}
	errs, err := observe.NewErrors(observe.SentryOptions{
		DSN:              "https://synthetic-public-key@sentry.example.invalid/1234",
		Release:          "test-revision",
		TracesSampleRate: tracesSampleRate(config.BoardProfile),
		Transport:        sink,
	})
	if err != nil {
		t.Fatal(err)
	}
	metrics := observe.NewMetrics()
	refreshGate := make(chan struct{})
	view, err := board.New(observedScoring{next: source}, board.WithLatestRunRefreshObserver(func(ctx context.Context) (context.Context, func()) {
		<-refreshGate
		return observe.StartBackground(ctx, metrics, errs, observe.BackgroundBoardRefresh)
	}))
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	handler := observe.InstrumentBoard(boardRoutes(view, verifier, "board.example.test", health), metrics, errs, slog.New(slog.NewJSONHandler(&logs, nil)))

	req := httptest.NewRequest(http.MethodGet, "/?market=kr", nil)
	req.Host = "board.example.test"
	req.Header.Set("Cf-Access-Jwt-Assertion", assertion)
	req.Header.Set(autotrader.RequestIDHeader, "board_123")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	close(refreshGate)
	if rr.Code != http.StatusOK {
		t.Fatalf("authorized board status = %d", rr.Code)
	}

	denied := httptest.NewRequest(http.MethodGet, "/symbol?symbol=SYNTHETIC-SYMBOL", nil)
	denied.Host = "board.example.test"
	deniedRR := httptest.NewRecorder()
	handler.ServeHTTP(deniedRR, denied)
	if deniedRR.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", deniedRR.Code)
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		found := false
		for _, tx := range sink.transactions() {
			found = found || tx.Transaction == observe.BackgroundBoardRefresh
		}
		if found {
			break
		}
		time.Sleep(time.Millisecond)
	}
	errs.Flush(time.Second)
	txs := sink.transactions()
	if len(txs) != 3 {
		t.Fatalf("sent %d transactions, want request, background refresh and rejected request", len(txs))
	}
	var board, refresh, rejected *sentry.Event
	for _, tx := range txs {
		switch tx.Transaction {
		case "GET /":
			board = tx
		case observe.BackgroundBoardRefresh:
			refresh = tx
		case "GET /symbol":
			rejected = tx
		}
	}
	for _, call := range []string{"foreground", "background"} {
		select {
		case id := <-ids:
			if id != "board_123" {
				t.Errorf("%s upstream ID = %q", call, id)
			}
		default:
			t.Errorf("%s upstream call missing", call)
		}
	}
	if rr.Header().Get(autotrader.RequestIDHeader) != "board_123" ||
		!strings.Contains(logs.String(), `"request_id":"board_123"`) {
		t.Errorf("request ID missing from response or board log: %s", logs.String())
	}
	if board == nil || refresh == nil || rejected == nil {
		t.Fatalf("transaction names = %q, %q, %q", txs[0].Transaction, txs[1].Transaction, txs[2].Transaction)
	}

	ops := spanOps(board)
	for _, op := range []string{observe.StageAuth, observe.StageScoringRuns, observe.StageRender} {
		if ops[op] == nil {
			t.Fatalf("board transaction lacks the %q span; has %d spans", op, len(board.Spans))
		}
	}
	if got := fmt.Sprint(ops[observe.StageScoringRuns].Data["queries"]); got != "1" {
		t.Fatalf("cold board scoring queries = %s, want 1", got)
	}
	refreshScoring := spanOps(refresh)[observe.StageScoringRuns]
	if refreshScoring == nil {
		t.Fatal("background refresh transaction lacks the scoring span")
	}
	if got := fmt.Sprint(refreshScoring.Data["queries"]); got != "1" {
		t.Fatalf("background scoring queries = %s, want 1", got)
	}
	metricsResponse := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(metricsResponse, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(metricsResponse.Body.String(), `factortrail_request_stage_duration_seconds_count{stage="scoring.runs"} 2`) {
		t.Fatalf("request and background scoring stages were not both measured:\n%s", metricsResponse.Body.String())
	}
	if got := fmt.Sprint(board.Extra["http.response.status_code"]); got != "200" {
		t.Fatalf("board status = %s, want 200", got)
	}

	denyOps := spanOps(rejected)
	if denyOps[observe.StageAuth] == nil || denyOps[observe.StageScoringRuns] != nil || denyOps[observe.StageRender] != nil {
		t.Fatalf("rejected request spans = %v, want auth only", denyOps)
	}
	if got := fmt.Sprint(rejected.Extra["http.response.status_code"]); got != "401" {
		t.Fatalf("rejected status = %s, want 401", got)
	}

	for _, tx := range txs {
		b, err := json.Marshal(tx)
		if err != nil {
			t.Fatal(err)
		}
		body := string(b)
		for _, leaked := range []string{assertion, "SYNTHETIC-SYMBOL", "market=kr"} {
			if strings.Contains(body, leaked) {
				t.Fatalf("transaction %q carries %q", tx.Transaction, leaked)
			}
		}
	}
}

func TestBoardStartsWhenMockReadCheckFails(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var fetched atomic.Int32
	original := http.DefaultTransport
	http.DefaultTransport = keysOnly{keys: stubJWKS{&key.PublicKey}, fetched: &fetched}
	t.Cleanup(func() { http.DefaultTransport = original })

	// The canceled startup context makes the probe fail without contacting a database.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dsn := "postgresql://reader@127.0.0.1:1/fixture?sslmode=disable"
	db, err := boarddata.OpenPostgres(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	env := map[string]string{
		config.EnvAccessTeamDomain: testTeam, config.EnvAccessAUD: testAUD, config.EnvAccessAllowedEmails: testMail,
		config.EnvScoringBaseURL: "http://127.0.0.1:1", config.EnvScoringReadToken: "synthetic-scoring",
	}
	cfg, err := config.Load([]string{"--profile", "board"}, func(name string) string { return env[name] })
	if err != nil {
		t.Fatal(err)
	}
	cfg.AutoTraderReads = "db"
	cfg.BoardData.PostgresDSN = dsn
	sink := &capturedEvents{}
	reports, err := observe.NewErrors(observe.SentryOptions{
		DSN: "https://synthetic-public-key@sentry.example.invalid/1234", Transport: sink,
	})
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	handler, err := newBoardHandler(ctx, cfg, logger, observe.NewMetrics(), reports,
		boardDataHealth(logger, func(context.Context) error { return nil }, func(context.Context) error { return nil }), db, nil)
	if err != nil {
		t.Fatal(err)
	}

	for range 2 {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if w.Code != http.StatusOK || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("healthz = %d headers=%v body=%q", w.Code, w.Header(), w.Body.String())
		}
	}
	wantErr := "mock read probe could not acquire a connection"
	if got := logs.String(); strings.Count(got, "board mock read check failed") != 1 || !strings.Contains(got, wantErr) {
		t.Fatalf("startup logs = %s", got)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.evs) != 1 || len(sink.evs[0].Exception) != 1 || sink.evs[0].Exception[0].Value != wantErr {
		t.Fatalf("startup events = %+v", sink.evs)
	}
	if selected := criterionMock(cfg, db, nil); selected != db {
		t.Fatalf("criterion source = %T, want the board DB", selected)
	}
}
