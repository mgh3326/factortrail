package auth

import (
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMCPReaderReachesOnlyMCPPosts(t *testing.T) {
	const reader = "fedcba9876543210fedcba9876543210.access"
	key, _, _ := testKeys(t)
	config := func(mcpReaders ...string) Config {
		return Config{
			TeamDomain: testTeam, AUD: testAUD, AllowedEmails: []string{testEmail},
			ReaderClientIDs: []string{testClientID}, MCPReaderClientIDs: mcpReaders,
			Now:        func() time.Time { return testNow },
			HTTPClient: &http.Client{Transport: &jwksTransport{t: t, keys: map[string]*rsa.PublicKey{"kid-a": &key.PublicKey}}},
		}
	}
	verifier := func(mcpReaders ...string) *Verifier {
		v, err := NewVerifier(config(mcpReaders...))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	on, off := verifier(" ", " "+reader+" "), verifier()
	named := func(cn string) string {
		c := serviceClaims()
		c["common_name"] = cn
		return assertion(t, c)
	}
	mixed := claims()
	mixed["common_name"] = reader
	stranger := claims()
	stranger["common_name"], stranger["email"] = reader, "stranger@example.com"
	operator := Identity{Email: testEmail}
	for name, tc := range map[string]struct {
		wrap              func(http.Handler) http.Handler
		method, assertion string
		want              int
		id                Identity
	}{
		"reader":                        {on.RequireMCP, "POST", named(reader), 204, Identity{MCPReader: reader}},
		"reader GET":                    {on.RequireMCP, "GET", named(reader), 403, Identity{}},
		"reader DELETE":                 {on.RequireMCP, "DELETE", named(reader), 403, Identity{}},
		"reader on an operator route":   {on.Require, "POST", named(reader), 403, Identity{}},
		"reader on a board read":        {on.RequireRead, "GET", named(reader), 403, Identity{}},
		"near miss":                     {on.RequireMCP, "POST", named(reader + "x"), 403, Identity{}},
		"no common_name":                {on.RequireMCP, "POST", named(""), 403, Identity{}},
		"board reader on MCP":           {on.RequireMCP, "POST", named(testClientID), 403, Identity{}},
		"reader with no list":           {off.RequireMCP, "POST", named(reader), 403, Identity{}},
		"operator":                      {on.RequireMCP, "POST", assertion(t, claims()), 204, operator},
		"operator email wins":           {on.RequireMCP, "POST", assertion(t, mixed), 204, operator},
		"unlisted email is not rescued": {on.RequireMCP, "POST", assertion(t, stranger), 403, Identity{}},
	} {
		t.Run(name, func(t *testing.T) {
			var got Identity
			h := tc.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got, _ = IdentityFrom(r.Context())
				got.ExpiresAt = time.Time{}
				w.WriteHeader(http.StatusNoContent)
			}))
			r := httptest.NewRequest(tc.method, "/mcp", nil)
			r.Header.Set(assertionHeader, tc.assertion)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want || got != tc.id {
				t.Errorf("status = %d, identity = %+v; want %d, %+v", w.Code, got, tc.want, tc.id)
			}
		})
	}
	if _, err := NewVerifier(config(testClientID)); err == nil || strings.Contains(err.Error(), testClientID) {
		t.Errorf("one id on both allowlists: err = %v, want an error that does not name the id", err)
	}
}
