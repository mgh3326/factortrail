package main

import (
	"bytes"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const syntheticAssertion = "SYNTHETIC-ASSERTION-VALUE-5b1e"

// fakeBoard serves the board's three pages and two assets, with the server
// timings a real board returns. It records every method and path it sees.
// requireAssertion, when set, must arrive in the assertion header. echo
// false makes it answer with a different request id.
type fakeBoard struct {
	mu        sync.Mutex
	requests  int
	nonGET    int
	paths     []string
	assertion string
	echo      bool
}

func (f *fakeBoard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests++
	f.paths = append(f.paths, r.URL.RequestURI())
	if r.Method != http.MethodGet {
		f.nonGET++
	}
	f.mu.Unlock()

	if f.assertion != "" && r.Header.Get(assertionHeader) != f.assertion {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id := r.Header.Get(requestIDHeader)
	if !f.echo {
		id = "not-the-sent-id"
	}
	w.Header().Set(requestIDHeader, id)
	switch {
	case r.URL.Path == "/":
		w.Header().Set("Server-Timing", "auth;dur=1.250, scoring.runs;dur=4.500, render;dur=0.500")
		fmt.Fprint(w, `<html><a href="/symbol?board=buy&amp;market=kr&amp;run=11111111-1111-4111-8111-111111111111&amp;symbol=AAA">AAA</a>`+
			`<link rel="stylesheet" href="/assets/app.css"><script src="/assets/htmx.min.js"></script></html>`)
	case r.URL.Path == "/symbol":
		w.Header().Set("Server-Timing", "auth;dur=1.000, scoring.symbol;dur=3.000, render;dur=0.400")
		fmt.Fprint(w, "<html>symbol</html>")
	case strings.HasPrefix(r.URL.Path, "/assets/"):
		fmt.Fprint(w, strings.Repeat("a", 1000))
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeBoard) counts() (total, nonGET int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests, f.nonGET
}

func writeAssertion(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "assertion")
	if err := os.WriteFile(path, []byte(syntheticAssertion+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func invoke(args ...string) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestMeasuresEveryScenarioAndJoinsTheServerTimings(t *testing.T) {
	fake := &fakeBoard{assertion: syntheticAssertion, echo: true}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	code, out, errs := invoke("-base", srv.URL, "-n", "3", "-assertion-file", writeAssertion(t), "-timeout", "5s")
	if code != 0 {
		t.Fatalf("exit = %d, stderr %q, stdout:\n%s", code, errs, out)
	}
	for _, want := range []string{"first-screen", "market-switch", "symbol-detail", "scoring.runs", "scoring.symbol"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "3/3") < 3 {
		t.Errorf("every load should join its server timings, report:\n%s", out)
	}
	// A first-screen or market-switch load is the page and its two assets:
	// three requests, so nine per scenario. The symbol page has no assets, so
	// its three loads are three requests. 9 + 9 + 3 = 21.
	if total, nonGET := fake.counts(); total != 21 || nonGET != 0 {
		t.Fatalf("server saw %d requests (%d not GET), want 21 GET", total, nonGET)
	}
	table, _, _ := strings.Cut(out, "server stages")
	for _, line := range strings.Split(table, "\n") {
		if f := strings.Fields(line); len(f) > 3 && f[0] == "first-screen" && f[3] != "3" {
			t.Errorf("first-screen requests = %s, want 3 per load:\n%s", f[3], out)
		}
		if f := strings.Fields(line); len(f) > 3 && f[0] == "symbol-detail" && f[3] != "1" {
			t.Errorf("symbol-detail requests = %s, want 1 per load:\n%s", f[3], out)
		}
	}
	if strings.Contains(out, syntheticAssertion) || strings.Contains(errs, syntheticAssertion) {
		t.Fatal("the assertion was printed")
	}
}

func TestEchoMismatchIsReportedAsUnjoined(t *testing.T) {
	fake := &fakeBoard{echo: false}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	code, out, _ := invoke("-base", srv.URL, "-n", "2")
	if code != 0 {
		t.Fatalf("exit = %d, want 0 (an unjoined load is reported, not failed)", code)
	}
	if !strings.Contains(out, "0/2") {
		t.Fatalf("unjoined loads not reported:\n%s", out)
	}
}

func TestRefusedLoadsExitOneAndNameTheStatusNotTheAssertion(t *testing.T) {
	fake := &fakeBoard{assertion: syntheticAssertion, echo: true}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	code, out, errs := invoke("-base", srv.URL, "-n", "2")
	if code != 1 {
		t.Fatalf("exit = %d, want 1 for refused loads", code)
	}
	if !strings.Contains(out, "(first status 401)") {
		t.Fatalf("refusal not reported with its status:\n%s", out)
	}
	if strings.Contains(out+errs, syntheticAssertion) {
		t.Fatal("the assertion leaked into the output")
	}
}

func TestRefusesBadInvocationsWithoutEchoingCredentials(t *testing.T) {
	const secretUser = "SYNTHETIC-USER-7c"
	for _, args := range [][]string{
		{},
		{"-base", "ftp://board.example.test"},
		{"-base", "https://" + secretUser + ":pw@board.example.test"},
		{"-base", "https://board.example.test/path"},
		{"-base", "https://board.example.test", "-n", "0"},
		{"-base", "https://board.example.test", "-n", "1000"},
		{"-base", "https://board.example.test", "-assertion-file", filepath.Join(t.TempDir(), "missing")},
	} {
		code, _, errs := invoke(args...)
		if code != 2 {
			t.Errorf("%v: exit = %d, want 2", args, code)
		}
		if strings.Contains(errs, secretUser) {
			t.Errorf("%v: stderr echoes the credential: %q", args, errs)
		}
	}
}

func TestPercentileIsNearestRank(t *testing.T) {
	vals := []float64{9, 1, 5, 3, 7, 2, 10, 4, 8, 6}
	if got := percentile(vals, 0.5); got != 5 {
		t.Errorf("p50 = %v, want 5", got)
	}
	if got := percentile(vals, 0.95); got != 10 {
		t.Errorf("p95 = %v, want 10", got)
	}
	if got := percentile([]float64{42}, 0.95); got != 42 {
		t.Errorf("p95 of one value = %v", got)
	}
	if got := percentile(nil, 0.5); !math.IsNaN(got) {
		t.Errorf("percentile of nothing = %v, want NaN", got)
	}
	if fmtMS(math.NaN()) != "-" {
		t.Error("an empty percentile should print as -")
	}
}

func TestParseServerTimingKeepsDurations(t *testing.T) {
	got := parseServerTiming("auth;dur=1.25, scoring.run;dur=12.5;desc=\"x\", bad, render;dur=oops")
	if len(got) != 2 || got["auth"] != 1.25 || got["scoring.run"] != 12.5 {
		t.Fatalf("parsed = %v", got)
	}
	if _, ok := got["render"]; ok {
		t.Fatal("a non-numeric duration was kept")
	}
}
