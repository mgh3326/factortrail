package auth

import (
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestQuizWriterAudienceRequiresVerifiedAssertionAndScopedRoute(t *testing.T) {
	const writerAUD = "synthetic-writer-aud"
	key, _, other := testKeys(t)
	v, err := NewVerifier(Config{
		TeamDomain: testTeam, AUD: testAUD, AllowedEmails: []string{testEmail},
		QuizWriterAUDs: map[string]string{writerAUD: "writer-a", "second-aud": "writer-b"},
		Now:            func() time.Time { return testNow },
		HTTPClient:     &http.Client{Transport: &jwksTransport{t: t, keys: map[string]*rsa.PublicKey{"kid-a": &key.PublicKey}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	c := claims()
	c["aud"] = []string{writerAUD}
	writer := assertion(t, c)
	bad := sign(t, jwt.SigningMethodRS256, "kid-a", c, other)
	ambiguousClaims := claims()
	ambiguousClaims["aud"] = []string{writerAUD, testAUD}
	ambiguous := assertion(t, ambiguousClaims)
	base := assertion(t, claims())
	for _, tc := range []struct {
		name, assertion, method, wantWriter string
		wrap                                func(http.Handler) http.Handler
		want                                int
	}{
		{"writer", writer, "POST", "writer-a", v.RequireQuizMCP, 204},
		{"base", base, "POST", "", v.RequireQuizMCP, 204},
		{"bad signature", bad, "POST", "", v.RequireQuizMCP, 401},
		{"ambiguous", ambiguous, "POST", "", v.RequireQuizMCP, 403},
		{"generic route", writer, "POST", "", v.Require, 403},
		{"board read", writer, "GET", "", v.RequireRead, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				id, _ := IdentityFrom(r.Context())
				if id.QuizWriter != tc.wantWriter || (id.Email != "") != (id.QuizWriter == "") {
					t.Errorf("identity = %+v", id)
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			r := httptest.NewRequest(tc.method, "/mcp", nil)
			r.Header.Set(assertionHeader, tc.assertion)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Errorf("status = %d, want %d", w.Code, tc.want)
			}
		})
	}
}
