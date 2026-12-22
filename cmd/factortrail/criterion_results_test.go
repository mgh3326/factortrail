package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/observe"
)

func listsTool(t *testing.T, h http.Handler, name, assertion string) bool {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	if assertion != "" {
		r.Header.Set("Cf-Access-Jwt-Assertion", assertion)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("tools/list = %d %.200s", w.Code, w.Body.String())
	}
	return strings.Contains(w.Body.String(), `"`+name+`"`)
}

// criterion_results reaches the served handler of the retro profile with one
// operator address. No database is reached: listing tools reads nothing.
func TestCriterionResultsIsServedByTheRetroProfile(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := config.Config{Profile: "retro", PredictionsDSN: predictionsDSN}
	cfg.Access.AllowedEmails = []string{"op@example.com"}
	h, err := newHandler(ctx, cfg, slog.New(slog.DiscardHandler), nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !listsTool(t, h, "criterion_results", "") {
		t.Error("criterion_results is not listed")
	}
}

// The board process serves the tool and the /criteria/{key}/results page.
func TestCriterionResultsIsServedByTheBoardProfile(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var fetched atomic.Int32
	original := http.DefaultTransport
	http.DefaultTransport = keysOnly{keys: stubJWKS{&key.PublicKey}, fetched: &fetched}
	t.Cleanup(func() { http.DefaultTransport = original })

	env := map[string]string{
		config.EnvAccessTeamDomain: testTeam, config.EnvAccessAUD: testAUD, config.EnvAccessAllowedEmails: testMail,
		config.EnvScoringBaseURL: "http://127.0.0.1:1", config.EnvScoringReadToken: "synthetic-scoring",
	}
	cfg, err := config.Load([]string{"--profile", "board"}, func(name string) string { return env[name] })
	if err != nil {
		t.Fatal(err)
	}
	cfg.PredictionsDSN = predictionsDSN // nothing listens there
	errs, err := observe.NewErrors(observe.SentryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handler, err := newBoardHandler(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), observe.NewMetrics(), errs, health, nil, nil)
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
	if !listsTool(t, handler, "criterion_results", assertion) {
		t.Error("criterion_results is not listed")
	}
	// The route is registered: the unreachable store answers, not a 404.
	r := httptest.NewRequest(http.MethodGet, "/criteria/learn-a/results", nil)
	r.Header.Set("Cf-Access-Jwt-Assertion", assertion)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "매매 기준 결과를 불러오지 못했습니다.") {
		t.Errorf("GET /criteria/learn-a/results = %d %.200s", w.Code, w.Body.String())
	}
}
