package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/boarddata"
)

// With PostgreSQL and Redis configured, newBoardHandler builds a second board
// handler for the live pages. That is the one that serves /zones, so it needs
// the Upbit market reader too. No server listens on the reader addresses: a
// wired reader reports a failed read, a missing one that it cannot read at all.
func TestLiveBoardZonesAskTheUpbitMarketReader(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"runs":[],"next_offset":null}`)
	}))
	defer upstream.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	// The verifier's JWKS client has no transport of its own.
	transport := http.DefaultTransport
	http.DefaultTransport = stubJWKS{&key.PublicKey}
	defer func() { http.DefaultTransport = transport }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader, err := boarddata.OpenPostgres(ctx, "postgres://reader:synthetic@127.0.0.1:1/board")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var cfg config.Config
	cfg.Profile = config.BoardProfile
	cfg.Access.TeamDomain, cfg.Access.AUD, cfg.Access.AllowedEmails = testTeam, testAUD, []string{testMail}
	cfg.ScoringBaseURL, cfg.ScoringReadToken = upstream.URL, "synthetic-token"
	cfg.BoardData = config.BoardData{
		PostgresDSN: "postgres://reader:synthetic@127.0.0.1:1/board", RedisDSN: "redis://127.0.0.1:1",
		StreamPrefix: "streams:", KeyPrefix: "keys:",
	}
	cfg.PublicHost = "board.example.test"
	handler, err := newBoardHandler(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), observe.NewMetrics(), nil,
		func(http.ResponseWriter, *http.Request) {}, reader)
	if err != nil {
		t.Fatal(err)
	}
	// The scoring source and the assertion check keep their own transports.
	http.DefaultTransport = transport

	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": "https://" + testTeam, "aud": testAUD, "email": testMail, "exp": time.Now().Add(time.Hour).Unix(),
	})
	token.Header["kid"] = "k1"
	assertion, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/zones?market=upbit", nil)
	r.Host = "board.example.test"
	r.Header.Set("Cf-Access-Jwt-Assertion", assertion)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "업비트 저장 분봉 시장 목록을 불러오지 못했습니다") {
		t.Fatalf("status %d, page does not show a market read:\n%s", w.Code, w.Body.String())
	}
}
