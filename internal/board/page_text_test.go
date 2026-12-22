package board

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/mgh3326/factortrail/internal/auth"
	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func readerFor(t *testing.T, h http.Handler) *PageReader {
	t.Helper()
	return NewPageReader(h)
}

func operatorCtx() context.Context {
	return auth.WithIdentity(context.Background(), auth.Identity{Email: "operator@example.com"})
}

// An allowlisted page comes back as text with its heading and without markup.
func TestPageReaderRendersBoardPageAsText(t *testing.T) {
	run := testRun("kr")
	rank := 1
	run.Boards["buy"] = append(run.Boards["buy"], at.ScoringRow{Name: "가상기업", Symbol: "SYN01", Rank: &rank, BuyStrength: "377/500", Readiness: "7e-1"})
	h := handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}})
	page, err := readerFor(t, h).Read(operatorCtx(), "/", "market=kr")
	if err != nil {
		t.Fatal(err)
	}
	if page.Status != 200 || page.Truncated {
		t.Fatalf("page = %d truncated=%v", page.Status, page.Truncated)
	}
	requireText(t, page.Text, "# 후보 점수표", "SYN01", "가상기업")
	rejectText(t, page.Text, "<", "hx-", "<script", "<form")
}

// The real approval detail page offers approve and deny buttons: the text keeps
// the proposal and drops the forms.
func TestPageReaderApprovalDetailDropsDecisionForms(t *testing.T) {
	h, fake := newOrderBoard(t, "", &fixture{})
	fake.ok(atDetail, approvalDetailJSON(approvalItemJSON("nonce-1", "hash-1", "")))
	page, err := readerFor(t, h).Read(operatorCtx(), "/order-approvals/proposal", "id="+orderProposalID)
	if err != nil {
		t.Fatal(err)
	}
	requireText(t, page.Text, "승인 상세", "70,000", "승인 대기")
	rejectText(t, page.Text, "nonce-1", "hash-1", "/order-approvals/confirm", `value=`, "action=approve", "승인\n", "거부\n")
	if len(fake.posts()) != 0 {
		t.Fatal("reading posted to AT")
	}
}

// Anything off the allowlist is refused before a handler runs.
func TestPageReaderRefusesWithoutCallingHandler(t *testing.T) {
	var calls atomic.Int32
	r := readerFor(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
	}))
	for _, path := range []string{
		"/strategies/confirm", "/order-approvals/confirm", "/order-requests/confirm", "/order-requests/preview",
		"/events", "/live-rsi", "/live-rsi/request", "/symbol/prices", "/symbol/context", "/signals", "/industry",
		"/order-approvals/approve", "/strategies/approve", "/assets/app.css", "/healthz", "/mcp",
		"", "movers", "//movers", "/movers/", "/Movers", "/movers?x=1", "/movers#", "/../movers", "/order-approvals/proposal/confirm",
	} {
		_, err := r.Read(operatorCtx(), path, "")
		if !errors.Is(err, ErrPageNotReadable) {
			t.Errorf("Read(%q) error = %v, want ErrPageNotReadable", path, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("handler ran %d times for refused paths", calls.Load())
	}
}

// A form with hidden nonce, hash and confirmation token fields, a button and a
// script never reach the text, and a link keeps no secret parameter.
func TestPageReaderStripsSecretsFromAllowlistedPage(t *testing.T) {
	const page = `<!doctype html><html><head><title>t</title><script>var nonce="SCRIPT-NONCE"</script><style>.x{}</style></head><body>
<h1>승인 상세</h1><p>안내 <b>본문</b></p>
<form method="post" action="/order-approvals/approve">
<input type="hidden" name="nonce" value="NONCE-123"><input type="hidden" name="approval_hash" value="HASH-456">
<input type="hidden" name="confirmation_token" value="TOKEN-789"><button>승인 확정</button></form>
<a href="/order-approvals/confirm?id=1&amp;action=approve">확인 화면으로</a>
<a href="/order-approvals/proposal?id=1&amp;nonce=NONCE-LINK&amp;approval_hash=HASH-LINK&amp;market=kr">상세</a>
<a href="javascript:alert(1)">js</a>
<noscript>NOSCRIPT</noscript><!-- COMMENT-NONCE -->
<table><thead><tr><th>단계</th><th>수량</th></tr></thead><tbody><tr><td>1</td><td>10<span>1,000원</span></td></tr></tbody></table>
<ul><li>하나</li><li>둘</li></ul>
</body></html>`
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(page))
	})
	got, err := readerFor(t, h).Read(operatorCtx(), "/order-approvals/proposal", "id=1")
	if err != nil {
		t.Fatal(err)
	}
	rejectText(t, got.Text, "NONCE", "HASH", "TOKEN", "승인 확정", "confirm", "javascript", "NOSCRIPT", "COMMENT", "<", "value=")
	requireText(t, got.Text, "# 승인 상세", "안내 본문", "확인 화면으로 상세 (/order-approvals/proposal?id=1&market=kr)",
		"단계 | 수량", "1 | 10 1,000원", "- 하나", "- 둘")
}

// The query is passed to the handler as given, and a bad one is refused.
func TestPageReaderPassesQueryThrough(t *testing.T) {
	var got string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<h1>x</h1>"))
	})
	r := readerFor(t, h)
	if _, err := r.Read(operatorCtx(), "/movers", "?market=kr&unknown=1"); err != nil {
		t.Fatal(err)
	}
	if got != "GET /movers?market=kr&unknown=1" {
		t.Fatalf("handler saw %q", got)
	}
	if _, err := r.Read(operatorCtx(), "/movers", "a=%zz"); err == nil {
		t.Fatal("an invalid query string was accepted")
	}
}

// Text above the cap ends with the truncated marker and stays valid UTF-8.
func TestPageReaderMarksTruncation(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<h1>제목</h1>" + strings.Repeat("<p>가나다라마바사</p>", 200)))
	})
	r := readerFor(t, h)
	r.limit = 500
	got, err := r.Read(operatorCtx(), "/", "")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Truncated || !strings.HasSuffix(got.Text, TruncatedMarker+"\n") {
		t.Fatalf("no truncated marker: truncated=%v tail=%q", got.Truncated, got.Text[max(0, len(got.Text)-120):])
	}
	if len(got.Text) > 500+len(TruncatedMarker)+2 {
		t.Fatalf("text is %d bytes, over the cap", len(got.Text))
	}
	if !strings.HasPrefix(got.Text, "# 제목") {
		t.Fatalf("head lost: %q", got.Text[:20])
	}
	small, err := readerFor(t, h).Read(operatorCtx(), "/", "")
	if err != nil || small.Truncated {
		t.Fatalf("a page under the cap was truncated: %v %v", small.Truncated, err)
	}
}

func TestCapTextWithExistingMarkerAtLimitBoundaries(t *testing.T) {
	marker := "\n" + TruncatedMarker + "\n"
	for _, n := range []int{7, 8, 9} {
		limit := 8
		input := strings.Repeat("x", n) + marker
		got, truncated := capText(input, limit, true)
		if !truncated {
			t.Errorf("n=%d: truncated=false", n)
		}
		if !utf8.ValidString(got) {
			t.Errorf("n=%d: output is not valid UTF-8", n)
		}
		if strings.Count(got, TruncatedMarker) != 1 {
			t.Errorf("n=%d: marker count = %d, text %q", n, strings.Count(got, TruncatedMarker), got)
		}
		if n <= limit && got != input {
			t.Errorf("n=%d: got %q, want original %q", n, got, input)
		}
		if n > limit && !strings.HasSuffix(got, marker) {
			t.Errorf("n=%d: marker missing from %q", n, got)
		}
	}

	text := "abc🙂z"
	got, truncated := capText(text+marker, 6, true)
	if !truncated || !utf8.ValidString(got) || strings.Count(got, TruncatedMarker) != 1 {
		t.Fatalf("multi-byte boundary: truncated=%v valid=%v marker count=%d text=%q", truncated, utf8.ValidString(got), strings.Count(got, TruncatedMarker), got)
	}
	plain, plainTruncated := capText("small", 8, false)
	if plain != "small" || plainTruncated {
		t.Fatalf("plain text = %q truncated=%v", plain, plainTruncated)
	}
}

// A handler's error status and redirect are reported, not followed.
func TestPageReaderReportsStatusAndRedirect(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/orders" {
			http.Redirect(w, r, "/orders?mode=live&nonce=SECRET", http.StatusFound)
			return
		}
		http.Error(w, "데이터 연결 필요", http.StatusServiceUnavailable)
	})
	r := readerFor(t, h)
	got, err := r.Read(operatorCtx(), "/movers", "")
	if err != nil || got.Status != 503 || !strings.Contains(got.Text, "데이터 연결 필요") {
		t.Fatalf("503 page = %+v, %v", got, err)
	}
	got, err = r.Read(operatorCtx(), "/orders", "")
	if err != nil || got.Status != 302 || strings.Contains(got.Text, "SECRET") || !strings.Contains(got.Text, "/orders?mode=live") {
		t.Fatalf("redirect page = %+v, %v", got, err)
	}
}
