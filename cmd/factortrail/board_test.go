package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestBoardProfileRequiresAccessEvenInDev(t *testing.T) {
	code, stderr := runProcess(t, nil, "serve", "--profile", "board", "--dev")
	if code != 2 || !strings.Contains(stderr, "board requires all Cloudflare Access settings") {
		t.Fatalf("status = %d, stderr = %q", code, stderr)
	}
	code, stderr = runProcess(t, accessEnv, "serve", "--profile", "board")
	if code != 2 || !strings.Contains(stderr, config.EnvScoringBaseURL) {
		t.Fatalf("status = %d, stderr = %q", code, stderr)
	}
}

func TestBoardViewWithoutOptionalReaderServesSymbolDetail(t *testing.T) {
	run := autotrader.ScoringRun{
		ScoringRunSummary: autotrader.ScoringRunSummary{
			ID: "11111111-1111-4111-8111-111111111111", Market: "kr", Session: "regular",
			CutoffAt: time.Date(2026, 11, 30, 5, 10, 0, 0, time.UTC),
			StoredAt: time.Date(2026, 11, 30, 5, 11, 0, 0, time.UTC),
		},
		Boards: map[string][]autotrader.ScoringRow{
			"buy":  {{Symbol: "207940", Factors: map[string]autotrader.ScoringFactor{"rsi": {Usage: "used"}}}},
			"sell": {},
		},
		FactorValidation: map[string]autotrader.FactorValidation{"rsi": {ValidationState: "validated"}},
		Symbol:           "207940",
	}
	h, err := newBoardView(boardSourceFixture{run: run}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	body := httptest.NewRecorder()
	h.ServeHTTP(body, httptest.NewRequest(http.MethodGet, "/symbol?market=kr&run="+run.ID+"&symbol=207940", nil))
	if body.Code != http.StatusOK || !strings.Contains(body.Body.String(), "207940") {
		t.Fatalf("symbol status=%d body=%q", body.Code, body.Body.String())
	}
}

type boardSourceFixture struct{ run autotrader.ScoringRun }

func (s boardSourceFixture) LatestRun(context.Context, string) ([]autotrader.ScoringRunSummary, error) {
	return []autotrader.ScoringRunSummary{s.run.ScoringRunSummary}, nil
}
func (s boardSourceFixture) Runs(context.Context, string) ([]autotrader.ScoringRunSummary, error) {
	return []autotrader.ScoringRunSummary{s.run.ScoringRunSummary}, nil
}
func (s boardSourceFixture) Run(context.Context, string, string) (autotrader.ScoringRun, error) {
	return s.run, nil
}
func (s boardSourceFixture) Symbol(context.Context, string, string, string) (autotrader.ScoringRun, error) {
	return s.run, nil
}

// blockingRunStream holds the SSE tail in XREAD BLOCK until the stream ends,
// so the expiry subtest observes a live connection without any stored runs.
type blockingRunStream struct{}

func (blockingRunStream) XReadBlock(ctx context.Context, _ string, _ string, _ int, _ time.Duration) ([]any, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (blockingRunStream) XRevRange(ctx context.Context, _ string, _ string, _ string, _ int) ([]any, error) {
	return nil, nil
}

// gatedScoring holds the background refresh until the cold request renders.
type gatedScoring struct {
	inner *autotrader.Scoring
	gate  chan struct{}
	first atomic.Bool
}

func (g *gatedScoring) LatestRun(ctx context.Context, market string) ([]autotrader.ScoringRunSummary, error) {
	return g.inner.LatestRun(ctx, market)
}

func (g *gatedScoring) Runs(ctx context.Context, market string) ([]autotrader.ScoringRunSummary, error) {
	if g.first.CompareAndSwap(false, true) {
		<-g.gate
	}
	return g.inner.Runs(ctx, market)
}

func (g *gatedScoring) Run(ctx context.Context, market, id string) (autotrader.ScoringRun, error) {
	return g.inner.Run(ctx, market, id)
}

func (g *gatedScoring) Symbol(ctx context.Context, market, id, symbol string) (autotrader.ScoringRun, error) {
	return g.inner.Symbol(ctx, market, id, symbol)
}

// Exercise the Access boundary with a signed assertion, real routes, and the
// real scoring provider backed by a synthetic HTTP response.
func TestBoardRoutesThroughAuth(t *testing.T) {
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		fmt.Fprint(w, `{"runs":[],"next_offset":null}`)
	}))
	defer upstream.Close()
	source, err := autotrader.NewScoring(upstream.URL, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	view, err := board.NewWithRunStream(&gatedScoring{inner: source, gate: gate}, blockingRunStream{})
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
	handler := boardRoutes(view, verifier, "board.example.test", health)
	for _, tc := range []struct {
		method, path, host, assertion string
		status                        int
		text                          string
	}{
		{"GET", "/healthz", "probe.example.test", "", 200, ""},
		{"GET", "/", "board.example.test", "", 401, ""},
		{"GET", "/?run=11111111-1111-4111-8111-111111111111", "board.example.test", "", 401, ""},
		{"GET", "/symbol", "board.example.test", "", 401, ""},
		{"GET", "/events?market=kr", "board.example.test", "", 401, ""},
		{"GET", "/events?market=kr", "other.example.test", assertion, 403, ""},
		{"GET", "/run-notice?market=kr", "board.example.test", "", 401, ""},
		{"GET", "/assets/run-notice.js", "board.example.test", "", 401, ""},
		{"GET", "/assets/run-notice.js", "board.example.test", assertion, 200, "new EventSource"},
		{"GET", "/assets/latest-refresh.js", "board.example.test", assertion, 200, "location.assign"},
		{"GET", "/assets/app.css", "board.example.test", "", 401, ""},
		{"GET", "/assets/htmx.min.js", "board.example.test", "", 401, ""},
		{"GET", "//assets/htmx.min.js", "board.example.test", "", 401, ""},
		{"GET", "/", "board.example.test", assertion + "x", 401, ""},
		{"GET", "/", "other.example.test", assertion, 403, ""},
		{"GET", "/", "board.example.test", assertion, 200, "선택한 시장에 저장된 점수 회차가 없습니다."},
		{"GET", "/assets/app.css", "board.example.test", assertion, 200, "color-scheme: light"},
		{"GET", "/assets/htmx.min.js", "board.example.test", assertion, 200, "2.0.10"},
		{"GET", "/mcp", "board.example.test", assertion, 404, ""},
		{"POST", "/", "board.example.test", assertion, 405, ""},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Host = tc.host
		r.Header.Set("Authorization", "Bearer synthetic")
		if tc.assertion != "" {
			r.Header.Set("Cf-Access-Jwt-Assertion", tc.assertion)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.text) {
			t.Errorf("%s %s: got %d, want %d and %q", tc.method, tc.path, w.Code, tc.status, tc.text)
		}
		if tc.status == 200 && w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s did not set no-store", tc.path)
		}
	}
	if calls := upstreamCalls.Load(); calls != 1 {
		t.Errorf("routes made %d upstream calls before background refresh, want one", calls)
	}
	close(gate)
	deadline := time.Now().Add(time.Second)
	for upstreamCalls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if calls := upstreamCalls.Load(); calls != 2 {
		t.Errorf("routes and background refresh made %d upstream calls, want two", calls)
	}
	t.Run("stream expires with the signed assertion", func(t *testing.T) {
		sign := func(exp time.Time) string {
			t.Helper()
			token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
				"iss": "https://" + testTeam, "aud": testAUD,
				"email": testMail, "exp": exp.Unix(),
			})
			token.Header["kid"] = "k1"
			value, err := token.SignedString(key)
			if err != nil {
				t.Fatal(err)
			}
			return value
		}
		server := httptest.NewServer(handler)
		defer server.Close()
		client := &http.Client{Timeout: 4 * time.Second}
		get := func(assertion string) *http.Response {
			t.Helper()
			req, err := http.NewRequest(http.MethodGet, server.URL+"/events?market=kr", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = "board.example.test"
			req.Header.Set("Cf-Access-Jwt-Assertion", assertion)
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { res.Body.Close() })
			return res
		}

		expires := time.Now().Truncate(time.Second).Add(2 * time.Second)
		assertion := sign(expires)
		res := get(assertion)
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("stream status with valid assertion = %d", res.StatusCode)
		}
		body, err := io.ReadAll(res.Body)
		var netErr net.Error
		if string(body) != ": connected\n\n" || (errors.As(err, &netErr) && netErr.Timeout()) ||
			time.Now().Before(expires.Add(-100*time.Millisecond)) {
			t.Fatalf("stream did not end at assertion expiry: body %q, error %v, expiry delta %s",
				body, err, time.Since(expires))
		}
		expired := get(assertion)
		defer expired.Body.Close()
		if expired.StatusCode != http.StatusUnauthorized {
			t.Fatalf("reopened with expired assertion inside verifier leeway: %d", expired.StatusCode)
		}
	})

}

func TestBoardDataHealth(t *testing.T) {
	for _, tc := range []struct {
		name        string
		dbFailed    bool
		cacheFailed bool
		want        int
	}{
		{"both reachable", false, false, http.StatusOK},
		{"postgres unavailable", true, false, http.StatusServiceUnavailable},
		{"redis unavailable", false, true, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(failed bool) func(context.Context) error {
				return func(ctx context.Context) error {
					if _, ok := ctx.Deadline(); !ok {
						t.Fatal("health check has no deadline")
					}
					if failed {
						return errors.New("postgres://reader:synthetic@db.example.test/board")
					}
					return nil
				}
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
			boardDataHealth(slog.New(slog.DiscardHandler), check(tc.dbFailed), check(tc.cacheFailed)).ServeHTTP(rec, req)
			if rec.Code != tc.want || rec.Body.Len() != 0 || rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("health: status %d, body length %d, cache %q", rec.Code, rec.Body.Len(), rec.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestBoardStartupRefusesInvalidReaderDSNsWithoutLeaking(t *testing.T) {
	settings := map[string]string{
		config.EnvAccessTeamDomain:    testTeam,
		config.EnvAccessAUD:           testAUD,
		config.EnvAccessAllowedEmails: testMail,
		config.EnvScoringBaseURL:      "http://scoring.example.test",
		config.EnvScoringReadToken:    "synthetic-scoring",
		config.EnvBoardPostgresDSN:    "postgres://reader:synthetic@db.example.test/board",
		config.EnvBoardRedisDSN:       "redis://reader:synthetic@cache.example.test",
		config.EnvBoardStreamPrefix:   "streams:",
		config.EnvBoardKeyPrefix:      "keys:",
	}
	for _, setting := range []string{config.EnvBoardPostgresDSN, config.EnvBoardRedisDSN} {
		t.Run(setting, func(t *testing.T) {
			valid := settings[setting]
			settings[setting] = "invalid://reader:synthetic@db.example.test"
			defer func() { settings[setting] = valid }()
			var env []string
			for key, value := range settings {
				env = append(env, key+"="+value)
			}
			code, stderr := runProcess(t, env, "serve", "--profile", "board")
			if code != 2 || !strings.Contains(stderr, setting) || strings.Contains(stderr, "synthetic") {
				t.Fatal("startup must refuse an invalid DSN and only name the setting")
			}
		})
	}
}

func TestBoardViewPassesStrategiesOption(t *testing.T) {
	client, err := autotrader.NewStrategies("http://127.0.0.1:1", "read-token", "")
	if err != nil {
		t.Fatal(err)
	}
	h, err := newBoardView(boardSourceFixture{}, nil, nil, board.WithStrategies(client))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/strategies", nil))
	// The upstream is closed, so the page answers its own failure, not 404.
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "upstream_unavailable") {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestTapeGatePrefersExplicitSetting(t *testing.T) {
	for _, tc := range []struct {
		name       string
		data       config.BoardData
		want       bool
		wantReason string
	}{
		{"unset keeps kistape", config.BoardData{StreamPrefix: "kistape:"}, true, "live tape on"},
		{"unset skips other prefixes", config.BoardData{StreamPrefix: "streams:"}, false, "not kistape"},
		{"explicit off wins", config.BoardData{StreamPrefix: "kistape:", LiveTape: "off"}, false, config.EnvBoardLiveTape},
		{"explicit on wins", config.BoardData{StreamPrefix: "streams:", LiveTape: "on"}, true, "live tape on"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			on, reason := tapeGate(tc.data)
			if on != tc.want || !strings.Contains(reason, tc.wantReason) {
				t.Fatalf("tapeGate = %v %q, want %v containing %q", on, reason, tc.want, tc.wantReason)
			}
		})
	}
}

// The startup path logs the tape decision exactly once, so an off or
// unconfigured tape is visible instead of silently absent.
func TestEmitTapeStateLogsOnce(t *testing.T) {
	var buf bytes.Buffer
	emitTapeState(slog.New(slog.NewJSONHandler(&buf, nil)), false, "disabled by "+config.EnvBoardLiveTape)
	if n := strings.Count(buf.String(), "\n"); n != 1 {
		t.Fatalf("off tape logged %d lines, want 1: %q", n, buf.String())
	}
	if !strings.Contains(buf.String(), "board live tape") || !strings.Contains(buf.String(), `"enabled":false`) {
		t.Fatalf("off tape log names nothing: %q", buf.String())
	}
}

// A service-token assertion (common_name, no email) on the allowlist reads the
// board but cannot write, and never reaches MCP.
func TestServiceTokenReadsBoardButNotMCP(t *testing.T) {
	const clientID = "0123456789abcdef0123456789abcdef.access"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := auth.NewVerifier(auth.Config{
		TeamDomain: testTeam, AUD: testAUD, AllowedEmails: []string{testMail}, ReaderClientIDs: []string{clientID},
		HTTPClient: &http.Client{Transport: stubJWKS{&key.PublicKey}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sign := func(c jwt.MapClaims) string {
		c["iss"], c["aud"], c["exp"] = "https://"+testTeam, testAUD, time.Now().Add(time.Hour).Unix()
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, c)
		tok.Header["kid"] = "k1"
		s, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	service := sign(jwt.MapClaims{"common_name": clientID})
	var boardHits, mcpHits atomic.Int32
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		boardHits.Add(1)
		identity, _ := auth.IdentityFrom(r.Context())
		fmt.Fprintf(w, "service=%s email=%q", identity.Service, identity.Email)
	})
	board := boardRoutes(inner, verifier, "board.example.test", health)
	mcp := assemble(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { mcpHits.Add(1) }), verifier, health)

	do := func(h http.Handler, method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Host = "board.example.test"
		r.Header.Set("Cf-Access-Jwt-Assertion", service)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := do(board, http.MethodGet, "/"); w.Code != http.StatusOK || w.Body.String() != `service=`+clientID+` email=""` {
		t.Fatalf("GET / = %d %q", w.Code, w.Body.String())
	}
	if w := do(board, http.MethodHead, "/"); w.Code != http.StatusOK {
		t.Fatalf("HEAD / = %d", w.Code)
	}
	if w := do(board, http.MethodGet, "/events?market=kr"); w.Code != http.StatusOK {
		t.Fatalf("GET /events = %d", w.Code)
	}
	reads := boardHits.Load()
	for _, path := range []string{"/strategies/approve", "/orders/approve", "/orders/request", "/"} {
		if w := do(board, http.MethodPost, path); w.Code != http.StatusForbidden {
			t.Fatalf("POST %s = %d, want 403", path, w.Code)
		}
	}
	if boardHits.Load() != reads {
		t.Fatal("a service POST reached the board handler")
	}
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		if w := do(mcp, m, "/mcp"); w.Code != http.StatusForbidden {
			t.Fatalf("%s /mcp = %d, want 403", m, w.Code)
		}
	}
	if mcpHits.Load() != 0 {
		t.Fatal("a service identity reached MCP")
	}
}

func TestBoardUpbitReadersCheckStartupAndReadiness(t *testing.T) {
	ctx := context.Background()
	cfg := config.Config{AutoTraderReads: "db", PredictionsDSN: "synthetic"}
	permissionDenied := errors.New("upbit SELECT denied")
	probeErr := permissionDenied
	probe := func(context.Context) error { return probeErr }
	ping := func(context.Context) error { return nil }
	if _, err := boardPostgresChecks(ctx, cfg, ping, probe); !errors.Is(err, permissionDenied) {
		t.Fatalf("startup = %v, want Upbit probe failure", err)
	}

	probeErr = nil
	check, err := boardPostgresChecks(ctx, cfg, ping, probe)
	if err != nil {
		t.Fatal(err)
	}
	probeErr = permissionDenied
	rec := httptest.NewRecorder()
	boardDataHealth(slog.New(slog.DiscardHandler), check, ping).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable || rec.Body.Len() != 0 {
		t.Fatalf("readiness after grant loss = %d %q", rec.Code, rec.Body.String())
	}

	cfg.ChartAPI.URL = "https://chart.example.test"
	if _, err := boardPostgresChecks(ctx, cfg, ping, probe); err != nil {
		t.Fatalf("chart API mode unexpectedly required the Upbit probe: %v", err)
	}
	cfg.ChartAPI.URL = ""
	cfg.AutoTraderReads = "http"
	if _, err := boardPostgresChecks(ctx, cfg, ping, probe); err != nil {
		t.Fatalf("HTTP mode unexpectedly required the Upbit probe: %v", err)
	}
}
