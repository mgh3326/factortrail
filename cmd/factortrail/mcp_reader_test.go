package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/mgh3326/factortrail/internal/config"
)

// The whole retro handler, as serve builds it: only the configured service
// token gets in, and without the setting it is refused as before.
func TestRetroHandlerAdmitsTheConfiguredMCPReader(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	real := http.DefaultTransport
	http.DefaultTransport = stubJWKS{&key.PublicKey}
	t.Cleanup(func() { http.DefaultTransport = real })
	const reader = "synthetic-reader.access"
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": "https://" + testTeam, "aud": []string{testAUD}, "common_name": reader,
		"iat": time.Now().Add(-time.Minute).Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	})
	tok.Header["kid"] = "k1"
	assertion, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		readers []string
		want    int
	}{"set": {[]string{reader}, 200}, "other": {[]string{"other.access"}, 403}, "unset": {nil, 403}} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cfg := config.Config{Profile: "retro", Access: config.Access{
				TeamDomain: testTeam, AUD: testAUD, AllowedEmails: []string{testMail}, MCPReaderClientIDs: tc.readers,
			}}
			h, err := newHandler(ctx, cfg, slog.New(slog.DiscardHandler), nil, nil, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept", "application/json, text/event-stream")
			r.Header.Set("Cf-Access-Jwt-Assertion", assertion)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.want, w.Body)
			}
			if tc.want != 200 {
				return
			}
			var out struct {
				Result struct {
					Tools []struct{ Name string }
				}
			}
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			// No predictions store or price reader here: the ten static read
			// tools and holdings, without the two mock tools.
			if len(out.Result.Tools) != 11 {
				t.Errorf("tools = %v", out.Result.Tools)
			}
			for _, tl := range out.Result.Tools {
				if strings.HasPrefix(tl.Name, "mock_") {
					t.Errorf("reader sees %s", tl.Name)
				}
			}
		})
	}
}
