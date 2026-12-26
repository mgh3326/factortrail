// Package auth verifies Cloudflare Access assertions and gates HTTP routes on
// them.
//
// The verifier is stricter than the code it grew from, on purpose:
//   - an assertion that is present must verify; there is no second credential
//     to fall back to (inbound bearer tokens do not exist in P0);
//   - the JWKS cache serves a stale set only inside a bounded grace after a
//     failed refresh, and only when the failure was transient (transport,
//     timeout or 5xx): a malformed body never extends trust, and past the
//     grace the request is refused;
//   - only RS256 is accepted, and the identity is the verified email claim,
//     never a plain header.
//
// The JWKS parsing and the overall shape of the key cache are adapted from
// github.com/mgh3326/handoffkeep at commit 4f45717f5cf451dc5b6e535585164c073b0803f8
// (internal/cfaccess/cfaccess.go), MIT License, Copyright (c) 2026 Kwanghyun Moon.
// Permission is granted under the MIT License terms reproduced in that
// repository's LICENSE file, which this repository's LICENSE matches. The
// changes are: no service-name identities, a bounded stale-key grace for
// transient refresh failures, a startup prefetch with background refresh, a
// bounded response body, a minimum RSA key size and an explicit minimum
// interval between refresh attempts.
package auth

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"math/rand/v2"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const assertionHeader = "Cf-Access-Jwt-Assertion"

const (
	// DefaultCacheTTL bounds how long a freshly fetched key set is trusted.
	DefaultCacheTTL = 10 * time.Minute
	// minRefreshInterval is the shortest gap between two JWKS fetch attempts,
	// successful or not. It stops unknown key IDs and outages from turning
	// every request into an outbound call.
	minRefreshInterval = 30 * time.Second
	// leeway is the clock skew tolerated on exp, nbf and iat.
	leeway = 30 * time.Second

	// fetchTimeout bounds one JWKS fetch.
	fetchTimeout = 10 * time.Second
	maxJWKSBytes = 1 << 20
	maxJWKSKeys  = 32
	minRSABits   = 2048
)

const (
	// staleGrace bounds how long past its TTL a successfully fetched set
	// stays usable after a transient refresh failure (transport, timeout
	// or 5xx). A malformed body never extends trust, and past the grace
	// expired keys are refused as before.
	staleGrace = 30 * time.Minute
	// retryBase and retryMax bound the background refresher's backoff
	// between failed attempts. refreshJitterMax spreads the scheduled
	// pre-TTL refresh and the retries so a recovering endpoint is not hit
	// by every replica at once.
	retryBase        = 5 * time.Second
	retryMax         = time.Minute
	refreshJitterMax = 30 * time.Second
)

// Verification failures. Callers map them to 401 and 403 and never expose
// more detail than that to the client.
var (
	ErrUnauthorized = errors.New("unauthorized")
	ErrForbidden    = errors.New("forbidden")
)

// Config configures a Verifier. HTTPClient and Now exist so tests can run
// without a network or a wall clock; production leaves both nil.
type Config struct {
	// TeamDomain is the Access team host name, for example
	// "example.cloudflareaccess.com". It is the token issuer
	// ("https://"+TeamDomain) and the JWKS host.
	TeamDomain string
	// AUD is the Access application audience tag.
	AUD string
	// QuizWriterAUDs maps separate Access application audiences to writer names.
	QuizWriterAUDs map[string]string
	// AllowedEmails is the exact, case-insensitive allowlist of operators.
	AllowedEmails []string
	// ReaderClientIDs is the exact-match allowlist of Cloudflare service-token
	// Client IDs (the assertion's common_name claim) that RequireRead admits as
	// read-only service identities. Empty means no service token is admitted
	// anywhere.
	ReaderClientIDs []string
	// MCPReaderClientIDs is the exact-match allowlist of service-token Client
	// IDs that RequireMCP admits as MCP readers. No ID may also be in
	// ReaderClientIDs. Empty means no service token reaches MCP.
	MCPReaderClientIDs []string

	HTTPClient *http.Client
	Now        func() time.Time
	Logger     *slog.Logger
}

// Identity is the verified principal of a request.
//
// An operator has Email set. A service-token identity has Service set to the
// token's Client ID and Email empty; only RequireRead lets it through. An MCP
// reader has only MCPReader set, to its Client ID; only RequireMCP lets it
// through, and the MCP server gives it the read-only tool set.
type Identity struct {
	Email      string
	Service    string
	QuizWriter string
	MCPReader  string
	ExpiresAt  time.Time
}

type identityKey struct{}

// IdentityFrom returns the identity that Require attached to ctx.
func IdentityFrom(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityKey{}).(Identity)
	return id, ok
}

// WithIdentity returns ctx carrying id as the verified identity. Require is
// the only production caller path; tests of handlers behind Require use this
// to stand in for it.
func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

// Verifier checks Access assertions against the team's published keys.
type Verifier struct {
	issuer  string
	aud     string
	writers map[string]string
	certs   string
	allowed map[string]struct{}
	readers map[string]struct{}
	// mcpReaders is never merged with readers: each admits to one surface.
	mcpReaders map[string]struct{}
	client     *http.Client
	now        func() time.Time
	log        *slog.Logger
	parser     *jwt.Parser

	mu          sync.Mutex // guards the fields below; never held across network I/O
	keys        map[string]*rsa.PublicKey
	fetchedAt   time.Time
	lastAttempt time.Time
	// lastTransient reports that the latest fetch attempt failed
	// transiently. Only then may the cached set serve past its TTL inside
	// the grace window.
	lastTransient bool
	// failCount sizes the background retry backoff; any success resets it.
	failCount int
	// bgStarted guards Start's refresher against a second launch.
	bgStarted bool
}

var teamDomainRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// NewVerifier validates cfg and returns a fail-closed verifier. An incomplete
// configuration is an error, never a disabled verifier.
func NewVerifier(cfg Config) (*Verifier, error) {
	team := asciiLower(strings.TrimSpace(cfg.TeamDomain))
	if team == "" {
		return nil, errors.New("access team domain is empty")
	}
	if !teamDomainRE.MatchString(team) {
		return nil, errors.New("access team domain must be a bare host name such as example.cloudflareaccess.com")
	}
	aud := strings.TrimSpace(cfg.AUD)
	if aud == "" {
		return nil, errors.New("access audience is empty")
	}
	allowed := make(map[string]struct{}, len(cfg.AllowedEmails))
	for _, e := range cfg.AllowedEmails {
		e = asciiLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if !validEmail(e) {
			return nil, errors.New("access email allowlist contains an entry that is not an email address")
		}
		allowed[e] = struct{}{}
	}
	if len(allowed) == 0 {
		return nil, errors.New("access email allowlist is empty")
	}

	readers := make(map[string]struct{}, len(cfg.ReaderClientIDs))
	for _, id := range cfg.ReaderClientIDs {
		if id = strings.TrimSpace(id); id != "" {
			readers[id] = struct{}{}
		}
	}
	mcpReaders := make(map[string]struct{}, len(cfg.MCPReaderClientIDs))
	for _, id := range cfg.MCPReaderClientIDs {
		if id = strings.TrimSpace(id); id == "" {
			continue
		}
		if _, ok := readers[id]; ok {
			return nil, errors.New("a service token client id is on both the board and the MCP reader allowlist")
		}
		mcpReaders[id] = struct{}{}
	}

	audiences := []string{aud}
	writers := make(map[string]string, len(cfg.QuizWriterAUDs))
	for writerAUD, writer := range cfg.QuizWriterAUDs {
		if writerAUD == "" || writerAUD == aud || strings.TrimSpace(writer) == "" {
			return nil, errors.New("invalid quiz writer audience configuration")
		}
		writers[writerAUD] = writer
		audiences = append(audiences, writerAUD)
	}

	v := &Verifier{
		issuer:  "https://" + team,
		aud:     aud,
		writers: writers,
		certs:   "https://" + team + "/cdn-cgi/access/certs",
		allowed: allowed,
		readers: readers,

		mcpReaders: mcpReaders,

		client: cfg.HTTPClient,
		now:    cfg.Now,
		log:    cfg.Logger,
	}
	if v.client == nil {
		v.client = defaultHTTPClient()
	}
	if v.now == nil {
		v.now = time.Now
	}
	if v.log == nil {
		v.log = slog.New(slog.DiscardHandler)
	}
	v.parser = jwt.NewParser(
		jwt.WithValidMethods([]string{"RS256"}),
		jwt.WithIssuer(v.issuer),
		jwt.WithAudience(audiences...),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(leeway),
		jwt.WithTimeFunc(v.now),
	)
	return v, nil
}

// defaultHTTPClient is the only outbound HTTP client in the service. It does
// not follow redirects, so the JWKS call cannot be steered to another host.
func defaultHTTPClient() *http.Client {
	return &http.Client{
		Timeout: fetchTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Verify checks one assertion. The error wraps ErrUnauthorized when the
// assertion is missing or invalid and ErrForbidden when it is valid for this
// application but is neither an allowlisted operator email nor an allowlisted
// service-token Client ID. A service identity comes back with Service set and
// Email empty; callers that are operator-only must check for it (Require does).
func (v *Verifier) Verify(ctx context.Context, assertion string) (Identity, error) {
	if assertion == "" {
		return Identity{}, fmt.Errorf("%w: no assertion", ErrUnauthorized)
	}
	claims := jwt.MapClaims{}
	_, err := v.parser.ParseWithClaims(assertion, claims, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		if strings.TrimSpace(kid) == "" {
			return nil, errors.New("assertion has no key id")
		}
		return v.keyFor(ctx, kid)
	})
	if err != nil {
		return Identity{}, fmt.Errorf("%w: %v", ErrUnauthorized, err)
	}
	expiration, err := claims.GetExpirationTime()
	if err != nil || expiration == nil {
		return Identity{}, fmt.Errorf("%w: assertion has no valid expiration", ErrUnauthorized)
	}
	audiences, err := claims.GetAudience()
	if err != nil {
		return Identity{}, fmt.Errorf("%w: invalid audience", ErrUnauthorized)
	}
	var matchedWriterAUD string
	for _, aud := range audiences {
		if v.writers[aud] == "" {
			continue
		}
		if (matchedWriterAUD != "" && matchedWriterAUD != aud) || slices.Contains(audiences, v.aud) {
			return Identity{}, fmt.Errorf("%w: ambiguous quiz writer audience", ErrForbidden)
		}
		matchedWriterAUD = aud
	}
	if matchedWriterAUD != "" {
		return Identity{QuizWriter: v.writers[matchedWriterAUD], ExpiresAt: expiration.Time}, nil
	}
	email, _ := claims["email"].(string)
	email = strings.TrimSpace(email)
	if email == "" {
		// A service-token assertion carries no email; it is not an operator.
		// It is admitted only when its common_name (the token's Client ID) is on
		// one of the two reader allowlists.
		cn, _ := claims["common_name"].(string)
		if _, ok := v.mcpReaders[cn]; ok && cn != "" {
			return Identity{MCPReader: cn, ExpiresAt: expiration.Time}, nil
		}
		if _, ok := v.readers[cn]; !ok || cn == "" {
			return Identity{}, fmt.Errorf("%w: assertion has no email claim", ErrForbidden)
		}
		return Identity{Service: cn, ExpiresAt: expiration.Time}, nil
	}
	if _, ok := v.allowed[asciiLower(email)]; !ok {
		return Identity{}, fmt.Errorf("%w: email is not on the allowlist", ErrForbidden)
	}
	return Identity{Email: email, ExpiresAt: expiration.Time}, nil
}

// Require wraps next so that only requests with a valid operator assertion
// reach it. It works for any route; a service identity is forbidden here
// whatever the method. The Authorization header is removed from the request
// next sees: the assertion is the only credential, and no bearer value may be
// mistaken for one downstream.
func (v *Verifier) Require(next http.Handler) http.Handler {
	return v.require(next, false, false)
}

// RequireRead is Require plus one admission: an allowlisted service-token
// identity passes for GET and HEAD only.
func (v *Verifier) RequireRead(next http.Handler) http.Handler {
	return v.require(next, true, false)
}

// RequireMCP is Require plus two admissions, both for MCP POST requests only: a
// verified quiz-writer audience and an allowlisted MCP reader service token.
// The MCP server must give each its own restricted tool set.
func (v *Verifier) RequireMCP(next http.Handler) http.Handler {
	return v.require(next, false, true)
}

func (v *Verifier) require(next http.Handler, readService, restrictedMCP bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values(assertionHeader)
		if len(values) != 1 {
			v.reject(w, r, fmt.Errorf("%w: expected exactly one assertion header, got %d", ErrUnauthorized, len(values)))
			return
		}
		id, err := v.Verify(r.Context(), strings.TrimSpace(values[0]))
		if err != nil {
			v.reject(w, r, err)
			return
		}
		if id.QuizWriter != "" && (!restrictedMCP || r.Method != http.MethodPost) {
			v.reject(w, r, fmt.Errorf("%w: quiz writer identity is not allowed here", ErrForbidden))
			return
		}
		if id.MCPReader != "" {
			if !restrictedMCP || r.Method != http.MethodPost {
				v.reject(w, r, fmt.Errorf("%w: MCP reader identity is not allowed here", ErrForbidden))
				return
			}
			v.log.Info("auth.mcp_reader_admitted", "service", id.MCPReader, "method", r.Method, "path", r.URL.Path)
		}
		if id.Service != "" {
			if !readService || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
				v.reject(w, r, fmt.Errorf("%w: service identity is not allowed here", ErrForbidden))
				return
			}
			v.log.Info("auth.service_admitted", "service", id.Service, "method", r.Method, "path", r.URL.Path)
		}
		r2 := r.WithContext(WithIdentity(r.Context(), id))
		r2.Header = r.Header.Clone()
		r2.Header.Del("Authorization")
		next.ServeHTTP(w, r2)
	})
}

func (v *Verifier) reject(w http.ResponseWriter, r *http.Request, err error) {
	status, body := http.StatusUnauthorized, `{"error":"unauthorized"}`
	if errors.Is(err, ErrForbidden) {
		status, body = http.StatusForbidden, `{"error":"forbidden"}`
	}
	v.log.Warn("auth.rejected", "status", status, "path", r.URL.Path, "reason", err.Error())
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// keyFor returns the public key for kid. A set inside its TTL serves known
// kids without any fetch, so request handling never waits on a fetch while
// a valid set exists. Otherwise it fetches a new set, at most once per
// minRefreshInterval. When the fetch fails with a transient error
// (transport, timeout or 5xx) the last successfully fetched set stays usable
// for staleGrace past its TTL; any other failure, or age past the grace,
// refuses the request. An unknown kid with a fresh set still triggers one
// fetch and then reports "unknown signing key".
func (v *Verifier) keyFor(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	now := v.now()
	v.mu.Lock()
	if v.keys != nil && now.Sub(v.fetchedAt) < DefaultCacheTTL {
		if key, ok := v.keys[kid]; ok {
			v.mu.Unlock()
			return key, nil
		}
	}
	if !v.lastAttempt.IsZero() && now.Sub(v.lastAttempt) < minRefreshInterval {
		if key, ok := v.servedStaleLocked(kid, now); ok {
			v.mu.Unlock()
			return key, nil
		}
		v.mu.Unlock()
		return nil, errors.New("signing key not available")
	}
	v.lastAttempt = now
	v.mu.Unlock()

	// The fetch runs without the state lock: requests with a usable set
	// never wait on it. Concurrent refreshes do not collapse into one;
	// minRefreshInterval keeps them from turning into a storm.
	// The key set is shared by every request, so its refresh must not depend
	// on the one request that triggered it: a client that disconnects must
	// not make the refresh fail for everyone. fetch applies its own timeout.
	keys, ferr := v.fetch(context.WithoutCancel(ctx))

	v.mu.Lock()
	defer v.mu.Unlock()
	now = v.now()
	if ferr != nil {
		v.lastTransient = ferr.transient
		v.failCount++
		v.logRefreshFailed(ferr)
		if ferr.transient {
			if key, ok := v.servedStaleLocked(kid, now); ok {
				// One line per refresh attempt that falls back to stale
				// keys; rate-limited requests that reuse them stay quiet.
				v.log.Warn("auth.keys_stale", "age", now.Sub(v.fetchedAt).Round(time.Second).String())
				return key, nil
			}
		}
		return nil, fmt.Errorf("refresh signing keys: %w", ferr.err)
	}
	v.keys, v.fetchedAt = keys, now
	v.failCount = 0
	v.lastTransient = false
	v.log.Info("auth.keys_refreshed", "keys", len(keys))
	if key, ok := keys[kid]; ok {
		return key, nil
	}
	return nil, errors.New("unknown signing key")
}

// servedStaleLocked reports the cached key for kid when the set is inside
// the grace window after a transient refresh failure. The caller holds mu.
func (v *Verifier) servedStaleLocked(kid string, now time.Time) (*rsa.PublicKey, bool) {
	if !v.lastTransient || v.keys == nil {
		return nil, false
	}
	if now.Sub(v.fetchedAt) >= DefaultCacheTTL+staleGrace {
		return nil, false
	}
	key, ok := v.keys[kid]
	return key, ok
}

// Start fetches the key set now and starts the background refresher on ctx.
// A failed startup fetch is logged and retried in the background, never
// fatal: requests are refused until the first successful fetch populates
// the cache. Call once per process.
func (v *Verifier) Start(ctx context.Context) {
	v.refreshOnce()
	v.mu.Lock()
	if v.bgStarted {
		v.mu.Unlock()
		return
	}
	v.bgStarted = true
	v.mu.Unlock()
	go v.loop(ctx)
}

// refreshOnce attempts one fetch unless another attempt just ran, and
// records the outcome. It reports whether it fetched.
func (v *Verifier) refreshOnce() bool {
	v.mu.Lock()
	now := v.now()
	if v.keys != nil && !v.lastAttempt.IsZero() && now.Sub(v.lastAttempt) < minRefreshInterval {
		v.mu.Unlock()
		return false
	}
	v.lastAttempt = now
	v.mu.Unlock()

	keys, ferr := v.fetch(context.Background())

	v.mu.Lock()
	defer v.mu.Unlock()
	now = v.now()
	if ferr != nil {
		v.lastTransient = ferr.transient
		v.failCount++
		v.logRefreshFailed(ferr)
		return true
	}
	v.keys, v.fetchedAt = keys, now
	v.failCount = 0
	v.lastTransient = false
	v.log.Info("auth.keys_refreshed", "keys", len(keys))
	return true
}

// loop renews the set at 70% of the TTL and retries failures with jittered
// backoff until ctx ends.
func (v *Verifier) loop(ctx context.Context) {
	for {
		delay := v.nextDelay()
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if v.refreshOnce() {
			continue
		}
		// Another attempt just ran (usually a request-triggered one);
		// recheck after the interval instead of sleeping to the next mark.
		retry := time.NewTimer(minRefreshInterval)
		select {
		case <-ctx.Done():
			retry.Stop()
			return
		case <-retry.C:
		}
	}
}

// nextDelay returns how long loop sleeps before the next attempt.
func (v *Verifier) nextDelay() time.Duration {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.keys == nil {
		return v.backoffLocked()
	}
	age := v.now().Sub(v.fetchedAt)
	if age >= DefaultCacheTTL {
		// Past the TTL the request path also refreshes; back off either way.
		return v.backoffLocked()
	}
	// Renew before the TTL so a slow fetch never lands on a request.
	delay := DefaultCacheTTL*7/10 - age
	return delay + jitterDelay(refreshJitterMax)
}

// backoffLocked grows the retry delay per consecutive failure, capped and
// jittered. The caller holds mu.
func (v *Verifier) backoffLocked() time.Duration {
	shift := v.failCount
	if shift > 6 {
		shift = 6
	}
	d := retryBase << shift
	if d > retryMax || d <= 0 {
		d = retryMax
	}
	return d + jitterDelay(d/2+1)
}

// jitterDelay returns a random duration in [0, max). It spreads the retries
// of every replica so a recovering endpoint is not hit all at once.
func jitterDelay(max time.Duration) time.Duration {
	if max <= 0 {
		return 0
	}
	return time.Duration(rand.Float64() * float64(max))
}

// fetchError is a JWKS fetch failure with its retry class. Transient covers
// transport errors, timeouts and 5xx statuses: the previous key set may stay
// in use inside the grace window. Anything else (another status, a non-JSON
// body, unusable keys) is permanent: it never extends trust in the old set.
type fetchError struct {
	err       error
	transient bool
	reason    string
	// status is the HTTP status for reason bad_status, else 0.
	status int
}

func (e *fetchError) Error() string { return e.err.Error() }
func (e *fetchError) Unwrap() error { return e.err }

func (v *Verifier) fetch(ctx context.Context) (map[string]*rsa.PublicKey, *fetchError) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.certs, nil)
	if err != nil {
		return nil, &fetchError{err: err, reason: "transport"}
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return nil, &fetchError{err: err, transient: true, reason: timeoutReason(err)}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &fetchError{
			err:       fmt.Errorf("JWKS request returned status %d", resp.StatusCode),
			transient: resp.StatusCode >= 500 && resp.StatusCode <= 599,
			reason:    "bad_status",
			status:    resp.StatusCode,
		}
	}
	if mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return nil, &fetchError{err: errors.New("JWKS response was not JSON"), reason: "invalid_body"}
	}
	var doc struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJWKSBytes)).Decode(&doc); err != nil {
		return nil, &fetchError{err: fmt.Errorf("decode JWKS: %w", err), reason: "invalid_body"}
	}
	if len(doc.Keys) > maxJWKSKeys {
		return nil, &fetchError{err: errors.New("JWKS holds too many keys"), reason: "invalid_body"}
	}
	keys := make(map[string]*rsa.PublicKey, len(doc.Keys))
	for _, raw := range doc.Keys {
		if key, ok := raw.rsaKey(); ok {
			keys[raw.Kid] = key
		}
	}
	if len(keys) == 0 {
		return nil, &fetchError{err: errors.New("JWKS contains no usable RSA keys"), reason: "invalid_body"}
	}
	return keys, nil
}

// timeoutReason classifies a client.Do failure for the refresh log. The raw
// error is kept for wrapping but never logged: it can carry the JWKS URL,
// which counts as configuration.
func timeoutReason(err error) string {
	var t interface{ Timeout() bool }
	if errors.As(err, &t) && t.Timeout() {
		return "timeout"
	}
	return "transport"
}

// logRefreshFailed records one line per failed refresh. The raw error is
// never logged: it can carry the JWKS URL, which counts as configuration.
func (v *Verifier) logRefreshFailed(ferr *fetchError) {
	if ferr.reason == "bad_status" {
		v.log.Warn("auth.keys_refresh_failed", "transient", ferr.transient, "reason", ferr.reason, "status", ferr.status)
		return
	}
	v.log.Warn("auth.keys_refresh_failed", "transient", ferr.transient, "reason", ferr.reason)
}

type jwk struct {
	Kid string `json:"kid"`
	Kty string `json:"kty"`
	N   string `json:"n"`
	E   string `json:"e"`
}

func (j jwk) rsaKey() (*rsa.PublicKey, bool) {
	if j.Kty != "RSA" || j.Kid == "" || j.N == "" || j.E == "" {
		return nil, false
	}
	n, err := base64.RawURLEncoding.DecodeString(j.N)
	if err != nil || len(n) == 0 {
		return nil, false
	}
	e, err := base64.RawURLEncoding.DecodeString(j.E)
	if err != nil || len(e) == 0 || len(e) > 8 {
		return nil, false
	}
	exponent := 0
	for _, b := range e {
		exponent = exponent<<8 | int(b)
	}
	if exponent < 3 {
		return nil, false
	}
	modulus := new(big.Int).SetBytes(n)
	if modulus.BitLen() < minRSABits {
		return nil, false
	}
	return &rsa.PublicKey{N: modulus, E: exponent}, true
}

func validEmail(e string) bool {
	at := strings.IndexByte(e, '@')
	return at > 0 && at < len(e)-1 && strings.Count(e, "@") == 1 && !strings.ContainsAny(e, " \t\r\n,")
}

// asciiLower folds only A-Z. strings.ToLower would also fold characters such
// as the Kelvin sign into ASCII letters, which an exact-match allowlist must
// not do.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// PrincipalKey returns the verifier-compatible, ASCII case-folded key for a
// verified login email. It preserves non-ASCII bytes so distinct principals do
// not collapse under Unicode case mappings.
func PrincipalKey(email string) string { return asciiLower(strings.TrimSpace(email)) }
