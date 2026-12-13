package board

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/autotrader/fake"
)

const chartToken = "synthetic-chart-token"

// chartUpstream serves synthetic KRW-BTC hourly bars and pivots through the
// retro fake. The bars run 00:00Z-11:00Z on 2026-01-02 with the 06:00 bar
// absent and the 08:00 bar stored without prices, and the 10:00 bar only
// partly covered by stored minutes.
type chartUpstream struct {
	*fake.Server
	mu    sync.Mutex
	query map[string]url.Values
	// pivots replaces the pivot rows when set; bars replaces the 1h bar rows.
	pivots string
	bars   string
}

func (u *chartUpstream) seen(path string) url.Values {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.query[path]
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

func chartPivotRow(kind, barTime, price, confirmed string, provisional bool) string {
	conf := "null"
	if confirmed != "" {
		conf = `"` + confirmed + `"`
	}
	extra := ""
	if provisional {
		extra = `,"missing_reason":"not_applicable"`
	}
	return fmt.Sprintf(`{"symbol":"KRW-BTC","market":"crypto","tf":"1h","kind":%q,"bar_time":%q,"price":%q,"currency":"KRW","venue":"upbit","confirmed_at":%s,"provisional":%t%s}`,
		kind, barTime, price, conf, provisional, extra)
}

func chartPivots() string {
	return "[" + strings.Join([]string{
		chartPivotRow("high", "2026-01-02T01:00:00Z", "64700000", "2026-01-02T04:00:00Z", false), // exceeded by the 05:00 close
		chartPivotRow("low", "2026-01-02T03:00:00Z", "64000000", "2026-01-02T06:00:00Z", false),
		chartPivotRow("high", "2026-01-02T09:00:00Z", "65000000", "2026-01-02T12:00:00Z", false),
		chartPivotRow("low", "2026-01-02T11:00:00Z", "64500000", "", true),
	}, ",") + "]"
}

func newChartUpstream(t *testing.T) *chartUpstream {
	t.Helper()
	u := &chartUpstream{query: map[string]url.Values{}}
	u.Server = fake.NewServer(t, chartToken)
	u.Server.Override = func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.query[r.URL.Path] = r.URL.Query()
		u.mu.Unlock()
		envelope := `{"as_of":"2026-01-02T12:30:00Z","data_as_of":"2026-01-02T12:00:00Z","timezone":"UTC","total":%d,"truncated":false,"limit":500,"cursor":null,"next_cursor":null,"unknowns":%s,"data":%s}`
		switch r.URL.Path {
		case "/trading/api/retro/v1/get_bars":
			rows := chartBars(r.URL.Query().Get("tf"))
			if u.bars != "" && r.URL.Query().Get("tf") == "1h" {
				rows = u.bars
			}
			fake.WriteJSON(w, http.StatusOK, []byte(fmt.Sprintf(envelope, 11, `[{"field":"data.8.missing_reason","reason":"missing_data"}]`, rows)))
		case "/trading/api/retro/v1/pivot_levels":
			rows := chartPivots()
			if u.pivots != "" {
				rows = u.pivots
			}
			fake.WriteJSON(w, http.StatusOK, []byte(fmt.Sprintf(envelope, 4, `[{"field":"data","reason":"incomplete_evidence"}]`, rows)))
		default:
			fake.WriteJSON(w, http.StatusNotFound, []byte(`{"code":"feature_off","message":"Feature unavailable."}`))
		}
	}
	return u
}

func chartHandler(t *testing.T, upstream *chartUpstream, extra ...Option) http.Handler {
	t.Helper()
	return chartHandlerFor(t, upstream, &fixture{}, extra...)
}

// chartHandlerFor is chartHandler over a stored-run source, for the run page.
func chartHandlerFor(t *testing.T, upstream *chartUpstream, source *fixture, extra ...Option) http.Handler {
	t.Helper()
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte(chartToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	provider, err := at.New(at.Config{BaseURL: upstream.URL, TokenFile: tokenPath})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 2, 21, 30, 0, 0, kst)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(source, append([]Option{WithChart(provider)}, extra...)...)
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

var chartDataBlock = regexp.MustCompile(`(?s)<script type="application/json" class="chart-data">(.*?)</script>`)

// chartJSON is the data block the browser draws from, decoded.
func chartJSON(t *testing.T, body string) chartData {
	t.Helper()
	m := chartDataBlock.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no chart data block in %.300s", body)
	}
	var d chartData
	if err := json.Unmarshal([]byte(m[1]), &d); err != nil {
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

	bars, pivots := upstream.seen("/trading/api/retro/v1/get_bars"), upstream.seen("/trading/api/retro/v1/pivot_levels")
	if bars.Get("tf") != "1h" || bars.Get("market") != "crypto" || bars.Get("symbol") != "KRW-BTC" {
		t.Errorf("get_bars query = %v, want 1h crypto KRW-BTC", bars)
	}
	if pivots.Get("tf") != "1h" || pivots.Get("include_provisional") != "true" || pivots.Get("market") != "crypto" {
		t.Errorf("pivot_levels query = %v, want 1h, include_provisional=true, crypto", pivots)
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
	pivotByLabel(t, d, "고점 65,000,000 · 소 · 확정 01-02 21:00 KST") // confirmed_at 12:00Z in KST
	pivotByLabel(t, d, "저점 64,000,000 · 소 · 확정 01-02 15:00 KST")
	prov := pivotByLabel(t, d, "저점 64,500,000 · 미확정")
	if !prov.Provisional || prov.Scale != "" {
		t.Errorf("provisional pivot = %+v, want a candidate without a scale", prov)
	}
	requireText(t, body, `aria-current="true"`, `class="chart-canvas"`, `data-data-url="/symbol/chart/data?market=upbit&amp;symbol=KRW-BTC&amp;tf=1h"`)
	rejectText(t, body, "확정 시각 미확인", "<svg")
}

func TestChartDimsAPivotThatLaterClosedBeyond(t *testing.T) {
	d := chartJSON(t, request(t, chartHandler(t, newChartUpstream(t)), http.MethodGet, chartPath+"1h", true, http.StatusOK))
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
		"미수집/불명 · data · 미완성 봉이 있어 피벗 판단 불가",
		"미수집/불명 · 행 1개 · 봉 누락",
	)
	rejectText(t, body, "NaN")
}

func TestChartTimeframeSwitchReadsDailyBars(t *testing.T) {
	upstream := newChartUpstream(t)
	h := chartHandler(t, upstream)
	first := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, first, `hx-get="/symbol/chart?market=upbit&amp;symbol=KRW-BTC&amp;tf=1d"`)
	body := request(t, h, http.MethodGet, chartPath+"1d", true, http.StatusOK)
	if got := upstream.seen("/trading/api/retro/v1/get_bars").Get("tf"); got != "1d" {
		t.Errorf("get_bars tf = %q, want 1d", got)
	}
	if got := upstream.seen("/trading/api/retro/v1/pivot_levels").Get("tf"); got != "1d" {
		t.Errorf("pivot_levels tf = %q, want 1d", got)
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
	upstream.Server.Override = func(w http.ResponseWriter, _ *http.Request) {
		fake.WriteJSON(w, http.StatusServiceUnavailable, []byte(`{"code":"upstream_unavailable","message":"Upstream unavailable."}`))
	}
	body := request(t, chartHandler(t, upstream), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, "AT 저장 봉을 불러오지 못했습니다 · upstream_unavailable")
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

// kr and us bars sit in order (no 24h slots), and the market reaches AT as is.
func TestChartReadsKRBarsInOrderWithoutInventingGaps(t *testing.T) {
	upstream := newChartUpstream(t)
	body := request(t, chartHandler(t, upstream), http.MethodGet, "/symbol/chart?market=kr&symbol=005930&tf=1h", true, http.StatusOK)
	if got := upstream.seen("/trading/api/retro/v1/get_bars").Get("market"); got != "kr" {
		t.Errorf("get_bars market = %q, want kr", got)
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
