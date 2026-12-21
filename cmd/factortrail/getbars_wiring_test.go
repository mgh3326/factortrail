package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/boarddata"
)

func TestBoardDBModeKeepsPredictionAndPlanReadersWithoutUpstream(t *testing.T) {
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
	cfg.AutoTraderReads = "db"
	cfg.BoardData.PostgresDSN = "postgres://reader:synthetic@127.0.0.1:1/board"
	errs, err := observe.NewErrors(observe.SentryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	boardRSI, err := boarddata.OpenPostgres(ctx, cfg.BoardData.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer boardRSI.Close()
	handler, err := newBoardHandler(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), observe.NewMetrics(), errs, health, boardRSI)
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
	r := httptest.NewRequest(http.MethodGet, "/plans", nil)
	r.Header.Set("Cf-Access-Jwt-Assertion", assertion)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code == http.StatusNotFound {
		t.Fatalf("db mode without upstream lost the /plans reader route: %d %.200s", w.Code, w.Body.String())
	}
}
