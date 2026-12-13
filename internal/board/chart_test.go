package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/autotrader/fake"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

const chartToken = "synthetic-chart-token"

// chartUpstream supplies chart bars directly. The HTTP fake counts any
// legacy AT traffic and serves auxiliary panel fixtures.
type chartUpstream struct {
	*fake.Server
	mu      sync.Mutex
	atCalls int
	reads   int
	last    chartseries.Request
	bars    string
	daily   string
	err     error
}

func (u *chartUpstream) seen() (chartseries.Request, int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.last, u.atCalls
}

func (u *chartUpstream) ReadChart(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.last = q
	u.reads++
	if u.err != nil {
		return chartseries.Result{}, u.err
	}
	raw := chartBars(q.TF)
	if u.bars != "" && q.TF == "1h" {
		raw = u.bars
	} else if u.daily != "" && q.TF == "1d" {
		raw = u.daily
	}
	var rows []at.BarRow
	if err := json.Unmarshal([]byte(raw), &rows); err != nil {
		return chartseries.Result{}, err
	}
	out := chartseries.Result{Source: chartseries.Database}
	for _, row := range rows {
		str := func(p *string) string {
			if p == nil {
				return ""
			}
			return *p
		}
		venue, segment := "upbit", ""
		if q.Market == "kr" {
			venue = "KRX"
			if q.TF == "1h" {
				segment = "KRX_REGULAR"
			}
		}
		r := chartseries.Row{At: row.Time, Venue: venue, Segment: segment, Open: str(row.OpenPrice), High: str(row.HighPrice),
			Low: str(row.LowPrice), Close: str(row.ClosePrice), Volume: str(row.Quantity)}
		b := chartseries.Bar{Row: r, End: row.Time.Add(chartStep(q.TF)), Complete: row.MissingReason == nil && row.CoverageReason == nil}
		if q.TF == "1h" {
			b.Expected = 60
		}
		if row.MissingReason != nil {
			out.Reasons = append(out.Reasons, "missing_data")
		}
		out.Bars = append(out.Bars, b)
	}
	sort.SliceStable(out.Bars, func(i, j int) bool { return out.Bars[i].At.Before(out.Bars[j].At) })
	return out, nil
}

func chartBarJSON(at time.Time, open, high, low, closing string, extra string) string {
	price := func(v string) string {
		if v == "" {
			return "null"
		}
		return `"` + v + `"`
	}
	missing := "null"
	if open == "" {
		missing = `"missing_data"`
	}
	return fmt.Sprintf(`{"symbol":"KRW-BTC","market":"crypto","time":%q,"open_price":%s,"high_price":%s,"low_price":%s,"close_price":%s,"quantity":"1","currency":"KRW","unit":"base_asset","source":"synthetic","venue":"upbit","adjusted":false,"missing_reason":%s,"basis":"inference"%s}`,
		at.UTC().Format(time.RFC3339), price(open), price(high), price(low), price(closing), missing, extra)
}

func chartBars(tf string) string {
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	if tf == "1d" {
		return "[" + chartBarJSON(day, "64000000", "65000000", "63000000", "64500000", "") + "]"
	}
	prices := map[int][4]string{
		0:  {"64300000", "64400000", "64200000", "64300000"},
		1:  {"64500000", "64700000", "64400000", "64600000"}, // high pivot 64,700,000
		2:  {"64600000", "64650000", "64500000", "64550000"},
		3:  {"64400000", "64500000", "64000000", "64100000"}, // low pivot 64,000,000
		4:  {"64100000", "64400000", "64100000", "64350000"},
		5:  {"64350000", "64900000", "64300000", "64800000"}, // closes above the 01:00 high
		7:  {"64800000", "64950000", "64700000", "64850000"},
		9:  {"64850000", "65000000", "64800000", "64900000"}, // high pivot 65,000,000
		10: {"64900000", "64950000", "64600000", "64650000"},
		11: {"64650000", "64800000", "64500000", "64700000"}, // provisional low 64,500,000
	}
	var rows []string
	for hour := 0; hour < 12; hour++ {
		at := day.Add(time.Duration(hour) * time.Hour)
		switch hour {
		case 6: // no row at all
		case 8:
			rows = append(rows, chartBarJSON(at, "", "", "", "", ""))
		case 10:
			p := prices[hour]
			rows = append(rows, chartBarJSON(at, p[0], p[1], p[2], p[3], `,"minutes_expected":60,"minutes_present":41,"coverage_reason":"collection_unproven"`))
		default:
			p := prices[hour]
			rows = append(rows, chartBarJSON(at, p[0], p[1], p[2], p[3], `,"minutes_expected":60,"minutes_present":60`))
		}
	}
	return "[" + strings.Join(rows, ",") + "]"
}

func newChartUpstream(t *testing.T) *chartUpstream {
	t.Helper()
	u := &chartUpstream{Server: fake.NewServer(t, chartToken)}
	u.Server.Override = func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.atCalls++
		u.mu.Unlock()
		fake.WriteJSON(w, http.StatusNotFound, []byte(`{"code":"feature_off","message":"Feature unavailable."}`))
	}
	return u
}

// levelChartUpstream has enough real neighbours to confirm two highs and
// one low. The default fixture exercises missing and incomplete bars.
func levelChartUpstream(t *testing.T) *chartUpstream {
	u := newChartUpstream(t)
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	bar := func(hour int, open, high, low, close string) string {
		return chartBarJSON(day.Add(time.Duration(hour)*time.Hour), open, high, low, close, "")
	}
	var rows []json.RawMessage
	if err := json.Unmarshal([]byte(chartBars("1h")), &rows); err != nil {
		t.Fatal(err)
	}
	rows[7] = json.RawMessage(bar(8, "64850000", "64900000", "64800000", "64850000"))
	rows[9] = json.RawMessage(bar(10, "64900000", "64950000", "64600000", "64650000"))
	rows = append([]json.RawMessage{json.RawMessage(bar(-1, "64300000", "64400000", "64200000", "64300000"))}, rows...)
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	u.bars = string(raw)
	return u
}

func chartHandler(t *testing.T, upstream *chartUpstream, extra ...Option) http.Handler {
	t.Helper()
	return chartHandlerFor(t, upstream, &fixture{}, extra...)
}

// chartHandlerFor is chartHandler over a stored-run source, for the run page.
func chartHandlerFor(t *testing.T, upstream *chartUpstream, source *fixture, extra ...Option) http.Handler {
	t.Helper()
	now := time.Date(2026, 1, 2, 21, 30, 0, 0, kst)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(source, append([]Option{WithChart(upstream), WithChartContextCalendar(chartProvider(t, upstream))}, extra...)...)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// chartProvider is the AT provider of upstream, for the prediction bar reader.
func chartProvider(t *testing.T, upstream *chartUpstream) *at.Provider {
	t.Helper()
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte(chartToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	provider, err := at.New(at.Config{BaseURL: upstream.URL, TokenFile: tokenPath})
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

const chartPath = "/symbol/chart?market=upbit&symbol=KRW-BTC&tf="

var chartDataBlock = regexp.MustCompile(`(?s)<div class="chart-data" hidden>(.*?)</div>`)

// chartJSON is the data block the browser draws from, decoded.
func chartJSON(t *testing.T, body string) chartData {
	t.Helper()
	m := chartDataBlock.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no chart data block in %.300s", body)
	}
	var d chartData
	if err := json.Unmarshal([]byte(html.UnescapeString(m[1])), &d); err != nil {
		t.Fatalf("chart data: %v", err)
	}
	return d
}

func pivotByLabel(t *testing.T, d chartData, text string) jPivot {
	t.Helper()
	for _, p := range d.Pivots {
		if strings.Contains(p.Label, text) {
			return p
		}
	}
	t.Fatalf("no pivot labelled %q in %+v", text, d.Pivots)
	return jPivot{}
}

func TestChartDrawsHourlyBarsWithConfirmedPivotLines(t *testing.T) {
	upstream := newChartUpstream(t)
	body := request(t, chartHandler(t, upstream), http.MethodGet, chartPath+"1h", true, http.StatusOK)

	if q, atCalls := upstream.seen(); q.TF != "1h" || q.Market != "crypto" || q.Symbol != "KRW-BTC" || atCalls != 0 {
		t.Errorf("chart request = %+v, AT calls = %d", q, atCalls)
	}
	d := chartJSON(t, body)
	candles := 0
	for _, b := range d.Bars {
		if b.S != "unknown" {
			candles++
		}
	}
	if candles != 10 || len(d.Bars) != 12 {
		t.Errorf("drawn candles = %d of %d slots, want the 10 bars that have prices of 12 slots", candles, len(d.Bars))
	}
	if d.Currency != "KRW" || d.StepSec != 3600 || d.Decimals != 0 {
		t.Errorf("currency/step/decimals = %s/%d/%d", d.Currency, d.StepSec, d.Decimals)
	}
	pivotByLabel(t, d, "저점 64,000,000 · 소 · 확정 01-02 15:00 KST")
	if len(d.Pivots) != 1 || d.Source != chartseries.Database {
		t.Errorf("pivots = %+v, source = %q", d.Pivots, d.Source)
	}
	requireText(t, body, `aria-current="true"`, `class="chart-canvas"`, `data-data-url="/symbol/chart/data?market=upbit&amp;symbol=KRW-BTC&amp;tf=1h"`)
	rejectText(t, body, "확정 시각 미확인", "<svg")
}

func TestChartDimsAPivotThatLaterClosedBeyond(t *testing.T) {
	d := chartJSON(t, request(t, chartHandler(t, levelChartUpstream(t)), http.MethodGet, chartPath+"1h", true, http.StatusOK))
	dimmed := 0
	for _, p := range d.Pivots {
		if p.Dim {
			dimmed++
		}
	}
	if dimmed != 1 {
		t.Errorf("dimmed pivots = %d, want only the one closed beyond", dimmed)
	}
	if p := pivotByLabel(t, d, "고점 64,700,000 · 소 · 확정 01-02 13:00 KST · 종가 이탈"); !p.Dim {
		t.Errorf("pivot = %+v, want dim", p)
	}
	// The provisional low and the untouched confirmed pivots stay solid.
	for _, text := range []string{"저점 64,000,000 · 소 · 확정 01-02 15:00 KST", "고점 65,000,000 · 소 · 확정 01-02 21:00 KST"} {
		if p := pivotByLabel(t, d, text); p.Dim || strings.Contains(p.Label, "종가 이탈") {
			t.Errorf("pivot %q = %+v, want solid", text, p)
		}
	}
}

func TestChartShowsUnknownCoverageNeverFlatBars(t *testing.T) {
	body := request(t, chartHandler(t, newChartUpstream(t)), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	d := chartJSON(t, body)
	// 06:00 has no stored row and 08:00 has no prices: two gaps, no prices drawn.
	gaps := map[string]string{}
	partial := 0
	for _, b := range d.Bars {
		switch b.S {
		case "unknown":
			gaps[time.Unix(b.T, 0).In(kst).Format("01-02 15:04")] = b.Why
			if b.O != "" || b.H != "" || b.C != "" {
				t.Errorf("unknown bar %+v carries prices", b)
			}
		case "partial":
			partial++
		}
	}
	if len(gaps) != 2 || gaps["01-02 15:00"] != "미수집/불명" || gaps["01-02 17:00"] != "미수집/불명 (봉 누락)" {
		t.Errorf("gaps = %v, want 15:00 and 17:00 KST", gaps)
	}
	if partial != 1 {
		t.Errorf("partial bars = %d, want the 10:00Z bar", partial)
	}
	requireText(t, body,
		"미수집/불명 · 2개 구간은 봉으로 그리지 않고 회색 띠로 표시했습니다",
		"미수집/불명 · 1개 봉은 분봉 수집 범위를 확인하지 못해 흐리게 표시했습니다",
		"미수집/불명 · data · 봉 누락",
	)
	rejectText(t, body, "NaN")
}

func TestChartTimeframeSwitchReadsDailyBars(t *testing.T) {
	upstream := newChartUpstream(t)
	h := chartHandler(t, upstream)
	first := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, first, `hx-get="/symbol/chart?market=upbit&amp;symbol=KRW-BTC&amp;tf=1d"`)
	body := request(t, h, http.MethodGet, chartPath+"1d", true, http.StatusOK)
	if q, calls := upstream.seen(); q.TF != "1d" || calls != 0 {
		t.Errorf("request = %+v, AT calls = %d", q, calls)
	}
	requireText(t, body, `data-tf="1d"`)
	if d := chartJSON(t, body); d.TF != "1d" || d.StepSec != 86400 || len(d.Bars) != 1 {
		t.Errorf("1d data = %s/%d/%d bars", d.TF, d.StepSec, len(d.Bars))
	}
}

func TestChartPageWithoutHTMXCarriesTheSwitchAsLinks(t *testing.T) {
	body := request(t, chartHandler(t, newChartUpstream(t)), http.MethodGet, chartPath+"1h", false, http.StatusOK)
	requireText(t, body, "<!doctype html>", `href="/symbol/chart?market=upbit&amp;symbol=KRW-BTC&amp;tf=1d"`)
}

func TestChartUpstreamFailureNamesTheCodeAndDrawsNothing(t *testing.T) {
	upstream := newChartUpstream(t)
	upstream.err = errors.New("fixture read failed")
	body := request(t, chartHandler(t, upstream), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, "차트 봉을 불러오지 못했습니다 · 읽기 실패")
	rejectText(t, body, "chart-data", "chart-canvas")
}

func TestChartIsOffWithoutASourceAndRejectsUnknownTimeframes(t *testing.T) {
	off, err := New(&fixture{})
	if err != nil {
		t.Fatal(err)
	}
	request(t, off, http.MethodGet, chartPath+"1h", true, http.StatusNotFound)
	request(t, chartHandler(t, newChartUpstream(t)), http.MethodGet, chartPath+"5m", true, http.StatusNotFound)
	request(t, chartHandler(t, newChartUpstream(t)), http.MethodGet, "/symbol/chart?market=nope&symbol=KRW-BTC&tf=1h", true, http.StatusNotFound)
}

func TestUpbitSymbolPageLoadsTheChartLazily(t *testing.T) {
	h := chartHandler(t, newChartUpstream(t))
	body := request(t, h, http.MethodGet, "/symbol?market=upbit&symbol=KRW-BTC", false, http.StatusOK)
	requireText(t, body, `id="symbol-chart"`, `hx-get="/symbol/chart?market=upbit&amp;symbol=KRW-BTC&amp;tf=1h"`, `hx-trigger="load"`, "src=\""+assetURL("chart.js")+"\"", "src=\""+assetURL("lightweight-charts.standalone.production.js")+"\"")
	off, err := New(&fixture{})
	if err != nil {
		t.Fatal(err)
	}
	rejectText(t, request(t, off, http.MethodGet, "/symbol?market=upbit&symbol=KRW-BTC", false, http.StatusOK), `id="symbol-chart"`)
}

// kr and us bars sit in order (no 24h slots), and the market reaches the bar reader as is.
func TestChartReadsKRBarsInOrderWithoutInventingGaps(t *testing.T) {
	upstream := newChartUpstream(t)
	body := request(t, chartHandler(t, upstream), http.MethodGet, "/symbol/chart?market=kr&symbol=005930&tf=1h", true, http.StatusOK)
	if q, calls := upstream.seen(); q.Market != "kr" || calls != 0 {
		t.Errorf("request = %+v, AT calls = %d", q, calls)
	}
	d := chartJSON(t, body)
	gaps := 0
	for _, b := range d.Bars {
		if b.S == "unknown" {
			gaps++
		}
	}
	if gaps != 1 || len(d.Bars) != 11 {
		t.Errorf("kr slots = %d with %d gaps, want 11 stored bars and only the priceless one a gap", len(d.Bars), gaps)
	}
}

// Exercise the same HTTP routes the browser uses with the real Fillwire client.
func TestChartViewsCountUpstreamCalls(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 30, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	direct := newChartUpstream(t)
	var apiCalls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiCalls.Add(1)
		if r.URL.Path != chartapi.BarsPath || r.URL.Query().Get("venue") != "upbit" {
			t.Errorf("unexpected Fillwire route %s", r.URL)
		}
		http.Error(w, "unsupported_series", http.StatusNotFound)
	}))
	t.Cleanup(api.Close)
	client, err := chartapi.New(api.URL, chartToken)
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(&fixture{}, WithChart(chartseries.Readers{API: client, Stored: direct}),
		WithChartContextCalendar(chartProvider(t, direct)), WithPredictions(&fakePredictions{rows: chartPredictionRows()}, nil))
	if err != nil {
		t.Fatal(err)
	}
	const data = "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h"
	totalFillwire, totalDB := 0, 0
	for _, tc := range []struct {
		label, url string
		want       int
	}{
		{"cold 1h HTML", chartPath + "1h", 1},
		{"cached 1h JSON", data, 0},
		{"cached 1h context bar read", data + "&panels=context", 0},
		{"cold 1d HTML", chartPath + "1d", 1},
		{"cached 1d JSON", strings.ReplaceAll(data, "tf=1h", "tf=1d"), 0},
	} {
		if w := serve(t, h, "GET", tc.url); w.Code != http.StatusOK {
			t.Fatalf("%s status %d: %s", tc.label, w.Code, w.Body.String())
		}
		_, atCalls := direct.seen()
		fillwire, db := int(apiCalls.Load())-totalFillwire, direct.reads-totalDB
		totalFillwire, totalDB = int(apiCalls.Load()), direct.reads
		t.Logf("%s: Fillwire=%d DB reads=%d AT=%d", tc.label, fillwire, db, atCalls)
		if fillwire != tc.want || db != tc.want || atCalls != 0 {
			t.Fatalf("%s: want Fillwire=%d DB reads=%d AT=0", tc.label, tc.want, tc.want)
		}
	}
}

type testChartSource func(context.Context, chartseries.Request) (chartseries.Result, error)

func (f testChartSource) ReadChart(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
	return f(ctx, q)
}

func TestKRChartSelectsKRXForCandlesAndPivots(t *testing.T) {
	for _, tf := range []string{"1h", "1d"} {
		t.Run(tf, func(t *testing.T) {
			upstream := newChartUpstream(t)
			src := testChartSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
				out := chartseries.Result{Source: chartseries.Database}
				for i, day := range []int{22, 23, 24, 26, 29} {
					at := time.Date(2025, 12, day, 0, 0, 0, 0, time.UTC)
					end := at.Add(11 * time.Hour)
					if tf == "1h" {
						at = time.Date(2026, 1, 2, i, 0, 0, 0, time.UTC)
						end = at.Add(time.Hour)
					}
					for _, venue := range []string{"KRX", "NTX"} {
						segment := ""
						if tf == "1h" {
							segment = "KRX_REGULAR"
							if venue == "NTX" {
								segment = "NXT_OVERLAP"
							}
						}
						h, c := "101", "100"
						if venue == "NTX" {
							h, c = "201", "200"
						}
						if i == 2 {
							h = "120"
							if venue == "NTX" {
								h = "220"
							}
						}
						out.Bars = append(out.Bars, chartseries.Bar{Row: chartseries.Row{
							At: at, Venue: venue, Segment: segment, Open: c, High: h, Low: "99", Close: c,
						}, End: end, Complete: true})
					}
				}
				return out, nil
			})
			h := chartHandler(t, upstream, WithChart(src))
			body := request(t, h, http.MethodGet, "/symbol/chart?market=kr&symbol=005930&tf="+tf, true, http.StatusOK)
			data := chartJSON(t, body)
			if len(data.Bars) != 5 {
				t.Fatalf("%s candle count = %d, want 5", tf, len(data.Bars))
			}
			for i, b := range data.Bars {
				if b.C != "100" || i > 0 && b.T <= data.Bars[i-1].T {
					t.Fatalf("%s candle %d is not an ordered KRX candle: %+v", tf, i, b)
				}
			}
			if len(data.Pivots) != 1 || data.Pivots[0].P != "120" || data.Pivots[0].Provisional {
				t.Fatalf("%s pivots = %+v, want one confirmed KRX pivot", tf, data.Pivots)
			}
		})
	}
}
