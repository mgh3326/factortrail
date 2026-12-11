package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/board"
)

// boardClient serves the board profile over HTTP, as the board process does,
// behind a stand-in for the Access verifier that attaches an operator identity.
func boardClient(t *testing.T, pages BoardPages, hook func(string, time.Duration, bool)) *gmcp.ClientSession {
	t.Helper()
	h, err := NewHandler(Options{Profile: "board", Version: "test", Board: pages, OnToolCall: hook})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := auth.WithIdentity(r.Context(), auth.Identity{Email: "operator@example.com"})
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)
	cs, err := gmcp.NewClient(&gmcp.Implementation{Name: "test-client", Version: "0"}, nil).
		Connect(ctxT(t), &gmcp.StreamableClientTransport{Endpoint: srv.URL, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func callBoardPage(t *testing.T, cs *gmcp.ClientSession, args map[string]any) (*gmcp.CallToolResult, error) {
	t.Helper()
	return cs.CallTool(ctxT(t), &gmcp.CallToolParams{Name: "board_page", Arguments: args})
}

func resultText(t *testing.T, res *gmcp.CallToolResult) string {
	t.Helper()
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*gmcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

type stubBoard struct {
	handler http.Handler
	reader  *board.PageReader
	calls   atomic.Int32
	mu      sync.Mutex
	email   string
}

func newStubBoard(body string) *stubBoard {
	s := &stubBoard{}
	s.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls.Add(1)
		id, _ := auth.IdentityFrom(r.Context())
		s.mu.Lock()
		s.email = id.Email
		s.mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(body))
	})
	s.reader = board.NewPageReader(s.handler)
	return s
}

func (s *stubBoard) Read(ctx context.Context, path, q string) (board.Page, error) {
	return s.reader.Read(ctx, path, q)
}

func TestBoardProfileListsOnlyBoardPage(t *testing.T) {
	cs := boardClient(t, newStubBoard("<h1>x</h1>"), nil)
	names := listNames(t, cs)
	if len(names) != 1 || names[0] != "board_page" {
		t.Fatalf("board profile tools = %v, want [board_page]", names)
	}
	res, err := cs.ListTools(ctxT(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Tools[0].Annotations == nil || !res.Tools[0].Annotations.ReadOnlyHint {
		t.Fatal("board_page is not marked read-only")
	}
	for _, path := range board.ReadablePages() {
		if !strings.Contains(res.Tools[0].Description, path) {
			t.Errorf("description does not name %s", path)
		}
	}
	// The retro tools are not served by the board profile, and the retro
	// profile does not serve board_page.
	if _, err := cs.CallTool(ctxT(t), &gmcp.CallToolParams{Name: "retro_day", Arguments: map[string]any{}}); err == nil {
		t.Fatal("the board profile served a retro tool")
	}
	retro, err := NewHandler(Options{Profile: "retro", Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if retro == nil {
		t.Fatal("no retro handler")
	}
	tools, _ := lookupProfile("retro")
	for _, tl := range tools {
		if tl.name == "board_page" {
			t.Fatal("the retro profile lists board_page")
		}
	}
}

func TestBoardPageReturnsHeadingAndReachesHandlerAsOperator(t *testing.T) {
	b := newStubBoard(`<html><body><h1>승인함</h1><form><input type="hidden" name="nonce" value="N-1"></form></body></html>`)
	var mu sync.Mutex
	var seen []reportedCall
	cs := boardClient(t, b, func(name string, _ time.Duration, failed bool) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, reportedCall{name, failed})
	})
	res, err := callBoardPage(t, cs, map[string]any{"path": "/order-approvals", "query": "market=kr"})
	if err != nil || res.IsError {
		t.Fatalf("call = %+v, %v", res, err)
	}
	text := resultText(t, res)
	if !strings.Contains(text, "# 승인함") || strings.Contains(text, "N-1") {
		t.Fatalf("text = %q", text)
	}
	if b.email != "operator@example.com" {
		t.Fatalf("handler saw identity %q, want the operator's", b.email)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != (reportedCall{"board_page", false}) {
		t.Fatalf("tool hook saw %v", seen)
	}
}

func TestBoardPageRefusesWithoutCallingHandler(t *testing.T) {
	b := newStubBoard("<h1>x</h1>")
	var mu sync.Mutex
	var seen []reportedCall
	cs := boardClient(t, b, func(name string, _ time.Duration, failed bool) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, reportedCall{name, failed})
	})
	for _, path := range []string{"/strategies/confirm", "/order-approvals/confirm", "/order-requests/confirm", "/events", "/live-rsi", "/nothing", "/movers?x=1"} {
		res, err := callBoardPage(t, cs, map[string]any{"path": path})
		if err == nil && (res == nil || !res.IsError) {
			t.Errorf("%s was served: %+v", path, res)
		}
	}
	if b.calls.Load() != 0 {
		t.Fatalf("the board handler ran %d times for refused paths", b.calls.Load())
	}
	// An argument the schema does not name is refused too.
	if res, err := callBoardPage(t, cs, map[string]any{"path": "/movers", "method": "POST"}); err == nil && !res.IsError {
		t.Fatal("an unknown argument was accepted")
	}
	if b.calls.Load() != 0 {
		t.Fatal("the board handler ran for an invalid call")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, c := range seen {
		if c.name != "board_page" || !c.failed {
			t.Fatalf("hook saw %v, want only failed board_page calls", seen)
		}
	}
}

func TestBoardPageReportsTruncationAndHandlerError(t *testing.T) {
	big := newStubBoard("<h1>제목</h1>" + strings.Repeat("<p>가나다라마바사아자차카타파하</p>", 8000))
	cs := boardClient(t, big, nil)
	res, err := callBoardPage(t, cs, map[string]any{"path": "/movers"})
	if err != nil || res.IsError {
		t.Fatalf("call = %+v, %v", res, err)
	}
	text := resultText(t, res)
	if !strings.HasSuffix(text, board.TruncatedMarker+"\n") || len(text) > board.DefaultPageTextLimit+len(board.TruncatedMarker)+2 {
		t.Fatalf("no truncated marker at the cap: %d bytes", len(text))
	}

	failing := &stubBoard{}
	failing.reader = board.NewPageReader(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "데이터 연결 필요", http.StatusServiceUnavailable)
	}))
	res, err = callBoardPage(t, boardClient(t, failing, nil), map[string]any{"path": "/orders"})
	if err != nil || !res.IsError || !strings.Contains(resultText(t, res), "HTTP 503") {
		t.Fatalf("503 page = %+v, %v", res, err)
	}
}
