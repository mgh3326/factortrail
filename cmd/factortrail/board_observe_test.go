package main

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/golang-jwt/jwt/v5"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// capturedEvents is the fake exporter: a Sentry transport that keeps what
// would have been sent.
type capturedEvents struct {
	mu  sync.Mutex
	evs []*sentry.Event
}

func (c *capturedEvents) Flush(time.Duration) bool       { return true }
func (c *capturedEvents) Configure(sentry.ClientOptions) {}
func (c *capturedEvents) Close()                         {}
func (c *capturedEvents) SendEvent(ev *sentry.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.evs = append(c.evs, ev)
}

func (c *capturedEvents) transactions() []*sentry.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*sentry.Event
	for _, ev := range c.evs {
		if ev.Type == "transaction" {
			out = append(out, ev)
		}
	}
	return out
}

func spanOps(ev *sentry.Event) map[string]*sentry.Span {
	out := map[string]*sentry.Span{}
	for _, s := range ev.Spans {
		out[s.Op] = s
	}
	return out
}

// A board request through the real handler stack is one transaction whose
// child spans are auth, the scoring read and the render. A rejected request
// has the auth span only.
func TestBoardRequestTransactionCarriesAuthScoringAndRender(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"runs":[],"next_offset":null}`)
	}))
	defer upstream.Close()
	source, err := autotrader.NewScoring(upstream.URL, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	view, err := board.New(observedScoring{next: source})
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

	sink := &capturedEvents{}
	errs, err := observe.NewErrors(observe.SentryOptions{
		DSN:              "https://synthetic-public-key@sentry.example.invalid/1234",
		Release:          "test-revision",
		TracesSampleRate: tracesSampleRate(config.BoardProfile),
		Transport:        sink,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := observe.Instrument(boardRoutes(view, verifier, "board.example.test", health), observe.NewMetrics(), errs, observe.BoardRoute)

	req := httptest.NewRequest(http.MethodGet, "/?market=kr", nil)
	req.Host = "board.example.test"
	req.Header.Set("Cf-Access-Jwt-Assertion", assertion)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("authorized board status = %d", rr.Code)
	}

	denied := httptest.NewRequest(http.MethodGet, "/symbol?symbol=SYNTHETIC-SYMBOL", nil)
	denied.Host = "board.example.test"
	deniedRR := httptest.NewRecorder()
	handler.ServeHTTP(deniedRR, denied)
	if deniedRR.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", deniedRR.Code)
	}

	errs.Flush(time.Second)
	txs := sink.transactions()
	if len(txs) != 2 {
		t.Fatalf("sent %d transactions, want 2", len(txs))
	}
	var board, rejected *sentry.Event
	for _, tx := range txs {
		switch tx.Transaction {
		case "GET /":
			board = tx
		case "GET /symbol":
			rejected = tx
		}
	}
	if board == nil || rejected == nil {
		t.Fatalf("transaction names = %q, %q", txs[0].Transaction, txs[1].Transaction)
	}

	ops := spanOps(board)
	for _, op := range []string{observe.StageAuth, observe.StageScoringRuns, observe.StageRender} {
		if ops[op] == nil {
			t.Fatalf("board transaction lacks the %q span; has %d spans", op, len(board.Spans))
		}
	}
	if got := fmt.Sprint(ops[observe.StageScoringRuns].Data["queries"]); got != "1" {
		t.Fatalf("scoring queries = %s, want 1", got)
	}
	if got := fmt.Sprint(board.Extra["http.response.status_code"]); got != "200" {
		t.Fatalf("board status = %s, want 200", got)
	}

	denyOps := spanOps(rejected)
	if denyOps[observe.StageAuth] == nil || denyOps[observe.StageScoringRuns] != nil || denyOps[observe.StageRender] != nil {
		t.Fatalf("rejected request spans = %v, want auth only", denyOps)
	}
	if got := fmt.Sprint(rejected.Extra["http.response.status_code"]); got != "401" {
		t.Fatalf("rejected status = %s, want 401", got)
	}

	for _, tx := range txs {
		b, err := json.Marshal(tx)
		if err != nil {
			t.Fatal(err)
		}
		body := string(b)
		for _, leaked := range []string{assertion, "SYNTHETIC-SYMBOL", "market=kr"} {
			if strings.Contains(body, leaked) {
				t.Fatalf("transaction %q carries %q", tx.Transaction, leaked)
			}
		}
	}
}
