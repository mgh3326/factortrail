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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/observe"
)

// keysOnly answers the Access key fetch, counting it, and refuses every other
// request of the default transport.
type keysOnly struct {
	keys    stubJWKS
	fetched *atomic.Int32
}

func (k keysOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != testTeam {
		return nil, errors.New("test refuses outside requests")
	}
	k.fetched.Add(1)
	return k.keys.RoundTrip(r)
}

// TestBoardPagesNeverWaitOnKeysOrScoring wires the board as serve does: the
// signing keys are fetched at start, and a scoring API that never answers does
// not hold the symbol page or the search.
func TestBoardPagesNeverWaitOnKeysOrScoring(t *testing.T) {
	release := make(chan struct{})
	var scoringCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scoringCalls.Add(1)
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer upstream.Close()
	defer close(release)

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
		config.EnvScoringBaseURL: upstream.URL, config.EnvScoringReadToken: "synthetic-scoring",
	}
	cfg, err := config.Load([]string{"--profile", "board"}, func(name string) string { return env[name] })
	if err != nil {
		t.Fatal(err)
	}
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
	if n := fetched.Load(); n != 1 {
		t.Fatalf("keys fetched %d times at start, want 1", n)
	}
	// The warm-up reads the four markets in the background.
	deadline := time.Now().Add(2 * time.Second)
	for scoringCalls.Load() < 4 {
		if time.Now().After(deadline) {
			t.Fatalf("warm-up made %d scoring calls, want 4", scoringCalls.Load())
		}
		time.Sleep(time.Millisecond)
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": "https://" + testTeam, "aud": testAUD, "email": testMail, "exp": time.Now().Add(time.Hour).Unix(),
	})
	token.Header["kid"] = "k1"
	assertion, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{
		"/symbol?market=kr&symbol=005930",
		"/symbol?market=kr&run=11111111-1111-4111-8111-111111111111&symbol=005930",
		"/symbol/search?market=kr&q=%EA%B0%80%EC%83%81",
	} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("Cf-Access-Jwt-Assertion", assertion)
		w := httptest.NewRecorder()
		start := time.Now()
		handler.ServeHTTP(w, req)
		if took := time.Since(start); w.Code != http.StatusOK || took > 2*time.Second {
			t.Fatalf("GET %s = %d in %s: %.200s", target, w.Code, took, w.Body.String())
		}
		if strings.HasPrefix(target, "/symbol?") && !strings.Contains(w.Body.String(), "/symbol/first-screen?") {
			t.Errorf("GET %s is not the deferred shell", target)
		}
	}
	if n := scoringCalls.Load(); n != 4 {
		t.Errorf("page requests added %d scoring calls", n-4)
	}
	if n := fetched.Load(); n != 1 {
		t.Errorf("keys fetched %d times, want only the fetch at start", n)
	}
}
