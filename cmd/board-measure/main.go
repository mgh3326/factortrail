// Command board-measure reads the candidate board's pages a number of times
// each and reports what a browser would see: time to first byte and the
// total time of the page, its size and request count, and the p50 and p95 of
// each. Every response carries the server's stage durations (Server-Timing)
// and echoes the X-Request-Id the tool sent, so each sample is joined to the
// server's timings for that request.
//
// It sends GET requests only and changes nothing on the board. Each load
// fetches the page's /assets files again, as a browser with a cold cache
// would. The optional assertion file holds the Cloudflare Access assertion
// for the board. Its contents are sent as a header and never printed.
//
// Usage:
//
//	board-measure -base https://board.example.com [-n 10] [-switch-market us]
//	              [-assertion-file PATH] [-timeout 15s]
//
// Exit status: 0 when every load succeeded, 1 when a load failed, 2 when the
// invocation is refused.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

const (
	assertionHeader = "Cf-Access-Jwt-Assertion"
	requestIDHeader = "X-Request-Id"
	maxIterations   = 200
	maxBodyBytes    = 8 << 20
)

var (
	symbolLinkRE = regexp.MustCompile(`href="(/symbol\?[^"]*)"`)
	assetRE      = regexp.MustCompile(`(?:src|href)="(/assets/[^"]+)"`)
)

// sample is one load of a scenario's page.
type sample struct {
	ttfb     time.Duration
	total    time.Duration
	bytes    int
	requests int
	joined   bool
	stages   map[string]float64 // server Server-Timing durations, in ms
}

// scenario is one page measured n times.
type scenario struct {
	name    string
	path    string
	samples []sample
	failed  int
	status  int // the first failing status, 0 when the failure was not a status
	skipped string
}

type statusError int

func (s statusError) Error() string { return "HTTP " + strconv.Itoa(int(s)) }

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("board-measure", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := fs.String("base", "", "board origin, such as https://board.example.com")
	n := fs.Int("n", 10, "loads per scenario, from 1 to 200")
	switchMarket := fs.String("switch-market", "us", "market for the market-switch scenario")
	assertionFile := fs.String("assertion-file", "", "file holding the Cloudflare Access assertion (optional)")
	timeout := fs.Duration("timeout", 15*time.Second, "timeout of each request")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	origin, err := checkBase(*base)
	if err != nil {
		fmt.Fprintf(stderr, "board-measure: %v\n", err)
		return 2
	}
	if *n < 1 || *n > maxIterations {
		fmt.Fprintf(stderr, "board-measure: -n must be from 1 to %d\n", maxIterations)
		return 2
	}
	var assertion string
	if *assertionFile != "" {
		raw, err := os.ReadFile(*assertionFile)
		if err != nil {
			fmt.Fprintf(stderr, "board-measure: cannot read the assertion file %s\n", *assertionFile)
			return 2
		}
		assertion = strings.TrimSpace(string(raw))
	}

	m := &meter{
		client: &http.Client{
			Timeout:       *timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		origin:    origin,
		assertion: assertion,
	}
	first := &scenario{name: "first-screen", path: "/"}
	switched := &scenario{name: "market-switch", path: "/?" + url.Values{"market": {*switchMarket}}.Encode()}
	symbol := &scenario{name: "symbol-detail"}

	firstBody := m.measure(first, *n)
	m.measure(switched, *n)
	if link := firstSymbolLink(firstBody); link != "" {
		symbol.path = link
		m.measure(symbol, *n)
	} else {
		symbol.skipped = "no symbol link on the first screen"
	}

	scenarios := []*scenario{first, switched, symbol}
	report(stdout, origin, *n, scenarios)
	for _, s := range scenarios {
		if s.failed > 0 {
			return 1
		}
	}
	return 0
}

// checkBase accepts an http or https origin with no credentials, path, query
// or fragment, and returns it without a trailing slash.
func checkBase(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", errors.New("-base must be an http or https origin")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", errors.New("-base must be an origin with no credentials, path, query or fragment")
	}
	return u.Scheme + "://" + u.Host, nil
}

// firstSymbolLink returns the first symbol-detail link of the first screen,
// unescaped, or "" when there is none.
func firstSymbolLink(body []byte) string {
	m := symbolLinkRE.FindSubmatch(body)
	if m == nil {
		return ""
	}
	return html.UnescapeString(string(m[1]))
}

type meter struct {
	client    *http.Client
	origin    string
	assertion string
}

// measure runs n loads of the scenario's page. It returns the first
// successful HTML body, which the symbol scenario reads its link from.
func (m *meter) measure(s *scenario, n int) []byte {
	var firstBody []byte
	for range n {
		body, sm, err := m.page(s.path)
		if err != nil {
			s.failed++
			var se statusError
			if s.status == 0 && errors.As(err, &se) {
				s.status = int(se)
			}
			continue
		}
		if firstBody == nil {
			firstBody = body
		}
		s.samples = append(s.samples, sm)
	}
	return firstBody
}

// page loads one page and then its assets. The timings are the page's own.
func (m *meter) page(path string) ([]byte, sample, error) {
	id, err := newRequestID()
	if err != nil {
		return nil, sample{}, err
	}
	body, ttfb, total, res, err := m.fetch(path, id)
	if err != nil {
		return nil, sample{}, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, sample{}, statusError(res.StatusCode)
	}
	sm := sample{
		ttfb:     ttfb,
		total:    total,
		bytes:    len(body),
		requests: 1,
		joined:   res.Header.Get(requestIDHeader) == id,
		stages:   parseServerTiming(res.Header.Get("Server-Timing")),
	}
	seen := map[string]bool{}
	for _, match := range assetRE.FindAllSubmatch(body, -1) {
		asset := string(match[1])
		if seen[asset] {
			continue
		}
		seen[asset] = true
		assetBody, _, _, assetRes, err := m.fetch(asset, "")
		if err != nil {
			return nil, sample{}, err
		}
		if assetRes.StatusCode != http.StatusOK {
			return nil, sample{}, statusError(assetRes.StatusCode)
		}
		sm.requests++
		sm.bytes += len(assetBody)
	}
	return body, sm, nil
}

// fetch performs one GET. id, when not empty, is sent as the request id. It
// returns the body, the time to the first response byte and the time to the
// end of the body.
func (m *meter) fetch(path, id string) (body []byte, ttfb, total time.Duration, res *http.Response, err error) {
	req, err := http.NewRequest(http.MethodGet, m.origin+path, nil)
	if err != nil {
		return nil, 0, 0, nil, err
	}
	if id != "" {
		req.Header.Set(requestIDHeader, id)
	}
	if m.assertion != "" {
		req.Header.Set(assertionHeader, m.assertion)
	}
	var first time.Time
	trace := &httptrace.ClientTrace{GotFirstResponseByte: func() { first = time.Now() }}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	start := time.Now()
	res, err = m.client.Do(req)
	if err != nil {
		return nil, 0, 0, nil, err
	}
	defer res.Body.Close()
	body, err = io.ReadAll(io.LimitReader(res.Body, maxBodyBytes))
	total = time.Since(start)
	if first.IsZero() {
		first = time.Now()
	}
	return body, first.Sub(start), total, res, err
}

func newRequestID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// parseServerTiming reads the dur of each entry of a Server-Timing value.
func parseServerTiming(v string) map[string]float64 {
	out := map[string]float64{}
	for _, entry := range strings.Split(v, ",") {
		parts := strings.Split(strings.TrimSpace(entry), ";")
		if len(parts) < 2 {
			continue
		}
		name := strings.TrimSpace(parts[0])
		for _, param := range parts[1:] {
			key, val, ok := strings.Cut(strings.TrimSpace(param), "=")
			if !ok || key != "dur" {
				continue
			}
			if f, err := strconv.ParseFloat(val, 64); err == nil {
				out[name] = f
			}
		}
	}
	return out
}

// percentile is the nearest-rank p-th percentile of vals, NaN when vals is
// empty.
func percentile(vals []float64, p float64) float64 {
	if len(vals) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), vals...)
	sort.Float64s(s)
	rank := min(max(int(math.Ceil(p*float64(len(s)))), 1), len(s))
	return s[rank-1]
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func fmtMS(v float64) string {
	if math.IsNaN(v) {
		return "-"
	}
	return strconv.FormatFloat(v, 'f', 1, 64)
}

func report(w io.Writer, origin string, n int, scenarios []*scenario) {
	fmt.Fprintf(w, "board-measure: %s, %d loads per scenario; times in ms, p50 and p95 (nearest rank)\n\n", origin, n)
	tab := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tab, "scenario\tok\tfailed\trequests\tttfb p50\tttfb p95\ttotal p50\ttotal p95\tbytes p50\tjoined")
	for _, s := range scenarios {
		if s.skipped != "" {
			fmt.Fprintf(tab, "%s\tskipped: %s\n", s.name, s.skipped)
			continue
		}
		var ttfb, total, bytes []float64
		var requests, joined int
		for _, sm := range s.samples {
			ttfb = append(ttfb, ms(sm.ttfb))
			total = append(total, ms(sm.total))
			bytes = append(bytes, float64(sm.bytes))
			requests = sm.requests
			if sm.joined {
				joined++
			}
		}
		failed := strconv.Itoa(s.failed)
		if s.status != 0 {
			failed += " (first status " + strconv.Itoa(s.status) + ")"
		}
		fmt.Fprintf(tab, "%s\t%d\t%s\t%d\t%s\t%s\t%s\t%s\t%s\t%d/%d\n", s.name, len(s.samples), failed, requests,
			fmtMS(percentile(ttfb, 0.5)), fmtMS(percentile(ttfb, 0.95)),
			fmtMS(percentile(total, 0.5)), fmtMS(percentile(total, 0.95)),
			fmtMS(percentile(bytes, 0.5)), joined, len(s.samples))
	}
	tab.Flush()

	fmt.Fprintln(w, "\nserver stages (Server-Timing, ms):")
	stageTab := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(stageTab, "scenario\tstage\tn\tp50\tp95")
	for _, s := range scenarios {
		byStage := map[string][]float64{}
		for _, sm := range s.samples {
			for name, dur := range sm.stages {
				byStage[name] = append(byStage[name], dur)
			}
		}
		names := make([]string, 0, len(byStage))
		for name := range byStage {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			vals := byStage[name]
			fmt.Fprintf(stageTab, "%s\t%s\t%d\t%s\t%s\n", s.name, name, len(vals),
				fmtMS(percentile(vals, 0.5)), fmtMS(percentile(vals, 0.95)))
		}
	}
	stageTab.Flush()
}
