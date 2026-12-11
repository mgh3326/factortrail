package main

import (
	"crypto/rand"
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/mcp"
)

type assertionTransport struct{ assertion string }

func (a assertionTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Cf-Access-Jwt-Assertion", a.assertion)
	return http.DefaultTransport.RoundTrip(r)
}

// The board process serves /mcp with board_page only, for the operator's Access
// identity. The read-only service token that the board pages admit for GET and
// HEAD does not pass /mcp, and the board routes keep their own behavior.
func TestBoardServesBoardPageToolForOperatorOnly(t *testing.T) {
	const clientID = "0123456789abcdef0123456789abcdef.access"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := auth.NewVerifier(auth.Config{
		TeamDomain: testTeam, AUD: testAUD, AllowedEmails: []string{testMail}, ReaderClientIDs: []string{clientID},
		HTTPClient: &http.Client{Transport: stubJWKS{&key.PublicKey}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sign := func(c jwt.MapClaims) string {
		c["iss"], c["aud"], c["exp"] = "https://"+testTeam, testAUD, time.Now().Add(time.Hour).Unix()
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, c)
		tok.Header["kid"] = "k1"
		s, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	operator := sign(jwt.MapClaims{"email": testMail})
	service := sign(jwt.MapClaims{"common_name": clientID})

	var boardHits atomic.Int32
	var gotEmail atomic.Value
	view := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		boardHits.Add(1)
		id, _ := auth.IdentityFrom(r.Context())
		gotEmail.Store(id.Email)
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<h1>후보 점수표</h1><form><input type="hidden" name="nonce" value="N-SECRET"></form>`))
	})
	mcpHandler, err := mcp.NewHandler(mcp.Options{Profile: "board", Version: "test", Board: board.NewPageReader(view)})
	if err != nil {
		t.Fatal(err)
	}
	h := withBoardMCP(boardRoutes(view, verifier, "", health), mcpHandler, verifier)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	// The service token passes the board's read route but not /mcp, whatever
	// the method, and nothing behind /mcp runs.
	do := func(assertion, method, path string) int {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader("{}"))
		req.Header.Set("Cf-Access-Jwt-Assertion", assertion)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := do(service, http.MethodGet, "/"); code != http.StatusOK {
		t.Fatalf("service GET / = %d, want 200 (the board read route is unchanged)", code)
	}
	reads := boardHits.Load()
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		if code := do(service, m, "/mcp"); code != http.StatusForbidden {
			t.Fatalf("service %s /mcp = %d, want 403", m, code)
		}
	}
	if code := do("", http.MethodPost, "/mcp"); code != http.StatusUnauthorized {
		t.Fatalf("anonymous POST /mcp = %d, want 401", code)
	}
	if boardHits.Load() != reads {
		t.Fatal("a refused /mcp call reached the board handler")
	}

	cs, err := gmcp.NewClient(&gmcp.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(),
		&gmcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", DisableStandaloneSSE: true,
			HTTPClient: &http.Client{Transport: assertionTransport{operator}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "board_page" {
		t.Fatalf("tools = %+v, %v; want only board_page", tools, err)
	}
	res, err := cs.CallTool(t.Context(), &gmcp.CallToolParams{Name: "board_page", Arguments: map[string]any{"path": "/"}})
	if err != nil || res.IsError {
		t.Fatalf("board_page = %+v, %v", res, err)
	}
	text := res.Content[0].(*gmcp.TextContent).Text
	if !strings.Contains(text, "# 후보 점수표") || strings.Contains(text, "N-SECRET") {
		t.Fatalf("text = %q", text)
	}
	if gotEmail.Load() != testMail {
		t.Fatalf("the board handler saw operator %q, want the verified email", gotEmail.Load())
	}
}
