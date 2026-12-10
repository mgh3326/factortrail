package auth

import (
	"bytes"
	"crypto/rsa"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const testClientID = "0123456789abcdef0123456789abcdef.access"

// serviceHarness runs the same verifier behind Require (MCP) and RequireRead
// (board); the counters prove which requests reached the code behind each.
type serviceHarness struct {
	t         *testing.T
	read, req http.Handler
	readHits  atomic.Int32
	reqHits   atomic.Int32
	logs      *bytes.Buffer
	identity  Identity
}

func newServiceHarness(t *testing.T, readerIDs []string) *serviceHarness {
	t.Helper()
	a, b, _ := testKeys(t)
	jw := &jwksTransport{t: t}
	jw.set(map[string]*rsa.PublicKey{"kid-a": &a.PublicKey, "kid-b": &b.PublicKey}, false)
	now := testNow
	h := &serviceHarness{t: t, logs: &bytes.Buffer{}}
	v, err := NewVerifier(Config{
		TeamDomain:      testTeam,
		AUD:             testAUD,
		AllowedEmails:   []string{testEmail},
		ReaderClientIDs: readerIDs,
		HTTPClient:      &http.Client{Transport: jw},
		Now:             func() time.Time { return now },
		Logger:          slog.New(slog.NewTextHandler(h.logs, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	h.read = v.RequireRead(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.readHits.Add(1)
		h.identity, _ = IdentityFrom(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
	h.req = v.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.reqHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	return h
}

func serviceClaims() jwt.MapClaims {
	c := claims()
	delete(c, "email")
	c["common_name"] = testClientID
	return c
}

func (h *serviceHarness) do(handler http.Handler, method, tok string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/", nil)
	r.Header.Set(assertionHeader, tok)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestRequireReadAdmitsAllowlistedServiceForGetAndHead(t *testing.T) {
	h := newServiceHarness(t, []string{" " + testClientID + " "})
	tok := assertion(t, serviceClaims())
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		if w := h.do(h.read, m, tok); w.Code != http.StatusNoContent {
			t.Fatalf("%s = %d, want 204", m, w.Code)
		}
	}
	if h.readHits.Load() != 2 {
		t.Fatalf("handler reached %d times, want 2", h.readHits.Load())
	}
	if h.identity.Service != testClientID || h.identity.Email != "" || h.identity.ExpiresAt.IsZero() {
		t.Fatalf("identity = %+v, want service %q, no email, an expiry", h.identity, testClientID)
	}
	logs := h.logs.String()
	if !strings.Contains(logs, "auth.service_admitted") || !strings.Contains(logs, "service="+testClientID) || strings.Contains(logs, "email") || strings.Contains(logs, tok) {
		t.Fatalf("admission log = %q", logs)
	}
}

func TestRequireReadRefusesServiceWritesBeforeHandler(t *testing.T) {
	h := newServiceHarness(t, []string{testClientID})
	tok := assertion(t, serviceClaims())
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
		w := h.do(h.read, m, tok)
		if w.Code != http.StatusForbidden || w.Body.String() != `{"error":"forbidden"}` {
			t.Fatalf("%s = %d %q, want 403 with the existing JSON body", m, w.Code, w.Body.String())
		}
	}
	if h.readHits.Load() != 0 {
		t.Fatalf("handler reached %d times, want 0", h.readHits.Load())
	}
}

func TestServiceCommonNameNotOnListIsForbidden(t *testing.T) {
	h := newServiceHarness(t, []string{testClientID})
	c := serviceClaims()
	c["common_name"] = "ffffffffffffffffffffffffffffffff.access"
	other := assertion(t, c)
	delete(c, "common_name")
	none := assertion(t, c)
	prefix := serviceClaims()
	prefix["common_name"] = testClientID + "x"
	for name, tok := range map[string]string{"other id": other, "no common_name": none, "near miss": assertion(t, prefix)} {
		if w := h.do(h.read, http.MethodGet, tok); w.Code != http.StatusForbidden {
			t.Fatalf("%s = %d, want 403", name, w.Code)
		}
	}
	if h.readHits.Load() != 0 {
		t.Fatal("handler was reached")
	}
}

func TestServiceAssertionWithoutReaderListIsForbiddenAsBefore(t *testing.T) {
	for name, ids := range map[string][]string{"unset": nil, "blank entries": {"", "  "}} {
		h := newServiceHarness(t, ids)
		tok := assertion(t, serviceClaims())
		for _, handler := range []http.Handler{h.read, h.req} {
			w := h.do(handler, http.MethodGet, tok)
			if w.Code != http.StatusForbidden || w.Body.String() != `{"error":"forbidden"}` {
				t.Fatalf("%s: = %d %q, want 403", name, w.Code, w.Body.String())
			}
		}
		if !strings.Contains(h.logs.String(), "assertion has no email claim") {
			t.Fatalf("%s: reject reason changed: %q", name, h.logs.String())
		}
		if h.readHits.Load()+h.reqHits.Load() != 0 {
			t.Fatalf("%s: handler was reached", name)
		}
	}
}

func TestRequireRefusesAllowlistedServiceOnEveryMethod(t *testing.T) {
	h := newServiceHarness(t, []string{testClientID})
	tok := assertion(t, serviceClaims())
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		if w := h.do(h.req, m, tok); w.Code != http.StatusForbidden {
			t.Fatalf("%s = %d, want 403", m, w.Code)
		}
	}
	if h.reqHits.Load() != 0 {
		t.Fatal("operator-only handler was reached")
	}
}

func TestOperatorEmailUnchangedWithReaderListSet(t *testing.T) {
	h := newServiceHarness(t, []string{testClientID})
	tok := assertion(t, claims())
	for _, handler := range []http.Handler{h.read, h.req} {
		for _, m := range []string{http.MethodGet, http.MethodPost} {
			if w := h.do(handler, m, tok); w.Code != http.StatusNoContent {
				t.Fatalf("%s = %d, want 204", m, w.Code)
			}
		}
	}
	if h.identity.Email != testEmail || h.identity.Service != "" {
		t.Fatalf("identity = %+v", h.identity)
	}
	if strings.Contains(h.logs.String(), "auth.service_admitted") {
		t.Fatal("operator request logged as service")
	}
}

func TestEmailAndCommonNameKeepsEmailPath(t *testing.T) {
	h := newServiceHarness(t, []string{testClientID})
	c := claims()
	c["common_name"] = testClientID
	if w := h.do(h.read, http.MethodPost, assertion(t, c)); w.Code != http.StatusNoContent || h.identity.Email != testEmail || h.identity.Service != "" {
		t.Fatalf("POST = %d identity %+v, want operator 204", w.Code, h.identity)
	}
	// An email that is not on the allowlist is not rescued by a listed common_name.
	c["email"] = "stranger@example.com"
	if w := h.do(h.read, http.MethodGet, assertion(t, c)); w.Code != http.StatusForbidden {
		t.Fatalf("stranger with listed common_name = %d, want 403", w.Code)
	}
}

func TestServiceAssertionStillFailsEveryJWTCheck(t *testing.T) {
	h := newServiceHarness(t, []string{testClientID})
	_, _, other := testKeys(t)
	a, _, _ := testKeys(t)
	mutate := func(f func(jwt.MapClaims)) string {
		c := serviceClaims()
		f(c)
		return assertion(t, c)
	}
	tests := map[string]string{
		"bad signature": sign(t, jwt.SigningMethodRS256, "kid-a", serviceClaims(), other),
		"wrong aud":     mutate(func(c jwt.MapClaims) { c["aud"] = []string{"someone-else"} }),
		"wrong iss":     mutate(func(c jwt.MapClaims) { c["iss"] = "https://evil.example.com" }),
		"expired":       mutate(func(c jwt.MapClaims) { c["exp"] = testNow.Add(-time.Hour).Unix() }),
		"no exp":        mutate(func(c jwt.MapClaims) { delete(c, "exp") }),
		"future iat":    mutate(func(c jwt.MapClaims) { c["iat"] = testNow.Add(time.Hour).Unix() }),
		"no kid":        sign(t, jwt.SigningMethodRS256, "", serviceClaims(), a),
		"alg none":      sign(t, jwt.SigningMethodNone, "kid-a", serviceClaims(), jwt.UnsafeAllowNoneSignatureType),
	}
	for name, tok := range tests {
		for _, m := range []string{http.MethodGet, http.MethodPost} {
			if w := h.do(h.read, m, tok); w.Code != http.StatusUnauthorized {
				t.Fatalf("%s %s = %d, want 401", name, m, w.Code)
			}
		}
	}
	if h.readHits.Load() != 0 {
		t.Fatal("handler was reached")
	}
}
