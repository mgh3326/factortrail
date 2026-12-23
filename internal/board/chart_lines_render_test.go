package board

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestChartPanelShowsChannelAndLineStatus(t *testing.T) {
	// Fixture read at 12:30Z: the 11:00Z bar (close 64,700,000) is the last
	// closed bar and the 12:00Z bar, not stored yet, is forming.
	body := request(t, chartHandler(t, levelChartUpstream(t)), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	d := chartJSON(t, body)
	if d.Chan == nil || d.Chan.Rule != "channel-v1" {
		t.Fatalf("channel = %+v, want channel-v1", d.Chan)
	}
	// Highs 64,700,000 (01:00Z) and 65,000,000 (09:00Z) rise 37,500 per slot;
	// the lowest confirmed low between them is 64,000,000 (03:00Z).
	labels := d.Chan.Lines[0].Label + " | " + d.Chan.Lines[1].Label
	if d.Chan.Lines[0].Kind != "upper" || labels != "채널 상단 65,075,000 | 채널 하단 64,300,000" {
		t.Errorf("channel lines = %q", labels)
	}
	if d.Chan.Lines[0].T2 != d.LastT || d.Chan.Lines[1].T2 != d.LastT {
		t.Errorf("channel lines end at %d/%d, want the last slot %d", d.Chan.Lines[0].T2, d.Chan.Lines[1].T2, d.LastT)
	}
	requireText(t, body,
		`aria-label="선 상태"`,
		"기준 마감 봉 01-02 20:00 KST 시작",
		// 65,000,000 high: last close 64,700,000 is below; never closed above.
		`<th scope="row">확정 고점(소) 65,000,000 · 01-02 18:00 KST 봉</th><td>65,000,000</td><td>마감 아래 · 종가 64,700,000</td><td>돌파 없음</td><td>형성 중: 불명</td>`,
		// 64,700,000 high: equal now, closed above at 14:00 KST (05:00Z) and came back at 19:00 KST.
		`<td>64,700,000</td><td>같음 · 종가 64,700,000</td><td>첫 돌파 01-02 14:00 KST 봉 (위로 마감) · 돌파 후 재진입 01-02 19:00 KST 봉 · 불명 봉 1개는 판단에서 제외</td>`,
		// 64,000,000 low: closes above it; the unknown bars after it are not counted.
		`<td>64,000,000</td><td>마감 위 · 종가 64,700,000</td><td>돌파 없음 · 불명 봉 1개는 판단에서 제외</td>`,
		`<th scope="row">채널 상단 (상승, channel-v1)</th><td>65,075,000</td><td>마감 아래 · 종가 64,700,000</td>`,
		`<th scope="row">채널 하단 (상승, channel-v1)</th><td>64,300,000</td><td>마감 위 · 종가 64,700,000</td>`,
	)
	rejectText(t, body, "채널 없음")
}

func TestChartFormingBarIsShownApartAndNeverCounted(t *testing.T) {
	h := chartHandler(t, newChartUpstream(t))
	// 11:30Z: the 11:00Z bar (close 64,700,000) is still forming and the last
	// closed bar, 10:00Z, has only partial minute coverage: unknown.
	nowFunc = func() time.Time { return time.Date(2026, 1, 2, 11, 30, 0, 0, time.UTC) }
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body,
		"기준 마감 봉 01-02 19:00 KST 시작 · 이 봉의 종가를 알 수 없어 불명",
		`<td>64,000,000</td><td>불명</td><td>돌파 없음 · 불명 봉 3개는 판단에서 제외</td><td>형성 중: 위</td>`,
	)
	rejectText(t, body, "마감 위 ·", "마감 아래 ·")
}

func TestChartHasNoChannelWithoutTwoHighsAndALowBetween(t *testing.T) {
	upstream := newChartUpstream(t)
	body := request(t, chartHandler(t, upstream), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, "채널 없음: 확정 고점 2개·저점 1개 필요", `aria-label="선 상태"`)
	if d := chartJSON(t, body); d.Chan != nil {
		t.Errorf("channel = %+v, want none", d.Chan)
	}
	rejectText(t, body, "채널 상단")
}

func TestChartDataEndpointCarriesTheDataAndTheServerRenderedStatus(t *testing.T) {
	h := chartHandler(t, levelChartUpstream(t))
	r := httptestGet(h, "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h")
	if r.Code != http.StatusOK || !strings.HasPrefix(r.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("data endpoint = %d %q", r.Code, r.Header().Get("Content-Type"))
	}
	var poll chartPoll
	if err := json.Unmarshal(r.Body.Bytes(), &poll); err != nil {
		t.Fatal(err)
	}
	if poll.Data == nil || len(poll.Data.Bars) != 13 || poll.Data.Chan == nil {
		t.Fatalf("poll data = %+v", poll.Data)
	}
	requireText(t, poll.StatusHTML, `aria-label="선 상태"`, "마감 아래 · 종가 64,700,000", "형성 중: 불명")
	request(t, h, http.MethodGet, "/symbol/chart/data?market=nope&symbol=KRW-BTC&tf=1h", false, http.StatusNotFound)
	request(t, h, http.MethodGet, "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=5m", false, http.StatusNotFound)
	off, err := New(&fixture{})
	if err != nil {
		t.Fatal(err)
	}
	request(t, off, http.MethodGet, "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h", false, http.StatusNotFound)
}

func TestVendoredLightweightChartsIsPinnedAndServed(t *testing.T) {
	const wantSHA = "c7dda807d662a95b3d257119ed315cec669e3bdf5aaece75c480a39307f23540" // lightweight-charts 4.2.3 standalone production
	file, err := os.ReadFile("assets/lightweight-charts.standalone.production.js")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(file)
	if got := hex.EncodeToString(sum[:]); got != wantSHA {
		t.Errorf("vendored file sha256 = %s, want the pinned %s (update the pin only with the license files)", got, wantSHA)
	}
	if !strings.Contains(string(file[:300]), "Licensed under Apache License 2.0") {
		t.Error("the vendored file lost its license header")
	}
	licence, err := os.ReadFile("assets/LIGHTWEIGHT-CHARTS-LICENSE")
	if err != nil || !strings.Contains(string(licence), "TradingView Lightweight Charts") || !strings.Contains(string(licence), "Apache License") {
		t.Errorf("license + notice file missing or incomplete: %v", err)
	}
	h, err := New(&fixture{})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/assets/lightweight-charts.standalone.production.js", "/assets/chart.js"} {
		r := httptestGet(h, path)
		if r.Code != http.StatusOK || !strings.HasPrefix(r.Header().Get("Content-Type"), "text/javascript") {
			t.Errorf("%s = %d %q", path, r.Code, r.Header().Get("Content-Type"))
		}
	}
	request(t, h, http.MethodGet, "/assets/LIGHTWEIGHT-CHARTS-LICENSE", false, http.StatusNotFound)
	if script, _ := os.ReadFile("assets/chart.js"); strings.Contains(string(script), "eval(") || strings.Contains(string(script), "innerHTML") && !strings.Contains(string(script), "status.innerHTML = poll.status_html") {
		t.Error("chart.js must not eval or write other HTML")
	}
}

// --- pivot scale and Fibonacci levels on synthetic bars -------------------

var scaleStart = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

// scaleBars are n hourly bars, high 100 / low 90, with these exceptions:
// slot 10 high 120 (the pivot high), slot 14 low 70 (the pivot low), slot 20
// high 110 with a higher high 111 at slot 22 (so slot 20 is only minor), and
// slot 24 low 80 with a lower low 79 at slot 27 (so slot 24 is only minor).
func scaleBars(n int) []chartBar {
	bars := make([]chartBar, n)
	for i := range bars {
		high, low := "100", "90"
		switch i {
		case 10:
			high = "120"
		case 14:
			low = "70"
		case 20:
			high = "110"
		case 22:
			high = "111"
		case 24:
			low = "80"
		case 27:
			low = "79"
		}
		bars[i] = chartBar{At: scaleStart.Add(time.Duration(i) * time.Hour), OpenS: "95", HighS: high, LowS: low, CloseS: "95", Known: true, Open: 95, High: 1, Low: 1, Close: 95}
	}
	return bars
}

func scalePivot(kind string, slot int, price string) autotrader.PivotRow {
	conf := scaleStart.Add(time.Duration(slot+3) * time.Hour) // confirmed when the 2nd bar after it closes
	p := price
	return autotrader.PivotRow{
		Kind: autotrader.PivotRowKind(kind), BarTime: scaleStart.Add(time.Duration(slot) * time.Hour), ConfirmedAt: &conf, Currency: "KRW", Price: &p,
	}
}

func scalePivots() []autotrader.PivotRow {
	return []autotrader.PivotRow{
		scalePivot("high", 10, "120"), scalePivot("low", 14, "70"), scalePivot("high", 20, "110"), scalePivot("low", 24, "80"),
	}
}

func scaleChart(bars int) chartData {
	v := &chartView{Market: "upbit", Symbol: "KRW-BTC", TF: "1h"}
	now := scaleStart.Add(time.Duration(bars)*time.Hour + 10*time.Minute)
	buildChartData(v, chartInput{bars: scaleBars(bars), pivots: scalePivots(), continuous: true, step: time.Hour, tf: "1h", now: now})
	return *v.Data
}

func fibEntry(t *testing.T, d chartData, scale string) jFib {
	t.Helper()
	for _, f := range d.Fib {
		if f.Scale == scale {
			return f
		}
	}
	t.Fatalf("no %s fib in %+v", scale, d.Fib)
	return jFib{}
}

func fibY(f jFib, ratio string) float64 {
	for _, l := range f.Levels {
		if l.Ratio == ratio {
			return l.Y
		}
	}
	return -1
}

func slotUnix(slot int) int64 { return scaleStart.Add(time.Duration(slot) * time.Hour).Unix() }

func TestPivotScaleClassifiesMajorAndMinorOnAFixture(t *testing.T) {
	d := scaleChart(30)
	want := map[float64]string{120: "major", 70: "major", 110: "minor", 80: "minor"}
	for _, p := range d.Pivots {
		if want[p.Y] != p.Scale {
			t.Errorf("pivot %s %s scale = %q, want %q", p.Kind, p.P, p.Scale, want[p.Y])
		}
	}
	if p := pivotByLabel(t, d, "고점 120 · 대"); p.Title != "고점 대" {
		t.Errorf("title = %q", p.Title)
	}
	pivotByLabel(t, d, "고점 110 · 소")
}

func TestFibLevelsOfTheLatestMajorAndMinorLegs(t *testing.T) {
	d := scaleChart(30)
	if len(d.Fib) != 2 {
		t.Fatalf("fib legs = %d, want major and minor", len(d.Fib))
	}
	major, minor := fibEntry(t, d, "major"), fibEntry(t, d, "minor")
	// Major leg: high 120 (slot 10) -> low 70 (slot 14), confirmed at slot 19
	// (the 5th bar after the low). price = 70 + 50*ratio.
	if major.FromT != slotUnix(19) {
		t.Errorf("major levels start at %d, want slot 19 (%d)", major.FromT, slotUnix(19))
	}
	for ratio, want := range map[string]float64{"0": 70, "0.382": 89.1, "0.5": 95, "0.618": 100.9, "0.786": 109.3, "0.886": 114.3, "1": 120, "1.13": 126.5, "1.272": 133.6, "1.618": 150.9} {
		if got := fibY(major, ratio); got < want-1e-9 || got > want+1e-9 {
			t.Errorf("major level %s = %v, want %v", ratio, got, want)
		}
	}
	// Minor leg: high 110 (slot 20) -> low 80 (slot 24), confirmed at slot 27.
	if minor.FromT != slotUnix(27) {
		t.Errorf("minor levels start at %d, want slot 27 (%d)", minor.FromT, slotUnix(27))
	}
	if got := fibY(minor, "0.5"); got != 95 {
		t.Errorf("minor 0.5 = %v, want 95", got)
	}
	for _, l := range major.Levels {
		if l.Ext != (l.Ratio == "1.13" || l.Ratio == "1.272" || l.Ratio == "1.618") {
			t.Errorf("level %s ext = %v", l.Ratio, l.Ext)
		}
		if l.P == "" || l.Title == "" {
			t.Errorf("level %+v lacks a price or title", l)
		}
	}
	if !strings.Contains(major.Summary, "시작 고점 120") || !strings.Contains(major.Summary, "끝 저점 70") {
		t.Errorf("summary = %q", major.Summary)
	}
}

func TestFibLevelsDoNotExistBeforeTheLegIsConfirmed(t *testing.T) {
	// Data through slot 26: the minor low at slot 24 is confirmed at slot 27,
	// so the minor leg is still the earlier low@14 -> high@20 (confirmed 23).
	d := scaleChart(27)
	minor := fibEntry(t, d, "minor")
	if minor.FromT != slotUnix(23) {
		t.Errorf("minor from = %d, want slot 23 while the slot-24 low is unconfirmed", minor.FromT)
	}
	if got := fibY(minor, "0"); got != 110 {
		t.Errorf("minor level 0 = %v, want the high 110 (leg 70 -> 110)", got)
	}
	// Data through slot 17: the major low at slot 14 needs 5 closed bars after
	// it (slot 19): it is minor, and there is no major leg yet.
	d = scaleChart(18)
	for _, f := range d.Fib {
		if f.Scale == "major" {
			t.Errorf("major fib exists before slot 19: %+v", f)
		}
	}
	minor = fibEntry(t, d, "minor")
	if minor.FromT != slotUnix(17) {
		t.Errorf("minor from = %d, want slot 17", minor.FromT)
	}
	if p := pivotByLabel(t, d, "저점 70"); p.Scale != "minor" {
		t.Errorf("low 70 scale = %q before its 5/5 window is complete, want minor", p.Scale)
	}
	// Data through slot 12: nothing is confirmed yet.
	if d = scaleChart(13); len(d.Fib) != 0 {
		t.Errorf("fib before any leg is confirmed: %+v", d.Fib)
	}
	for _, f := range scaleChart(30).Fib {
		for _, l := range f.Levels {
			if l.Y == 0 {
				t.Errorf("level %+v has no price", l)
			}
		}
	}
}

func TestFibToggleAndLegendAreRenderedForTheFixture(t *testing.T) {
	// The HTTP fixture has no 5/5 majors but confirmed minor pivots: a leg
	// high 64.7M -> low 64.0M exists, confirmed at slot 6 (06:00Z).
	body := request(t, chartHandler(t, levelChartUpstream(t)), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	d := chartJSON(t, body)
	if len(d.Fib) != 1 || d.Fib[0].Scale != "minor" || d.Fib[0].FromT != slotUnix(6) {
		t.Fatalf("fib = %+v, want one minor leg from slot 6", d.Fib)
	}
	requireText(t, body, `class="chart-fib-toggle" checked`, "피보나치 소 구간 · 시작 고점 64,700,000", "끝 저점 64,000,000")
}

func httptestGet(h http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

func TestChartRendersBreachedChannelAsInvalid(t *testing.T) {
	h := chartHandler(t, levelChartUpstream(t))
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	d := chartJSON(t, body)
	if d.Chan == nil || d.Chan.Validity != channelInvalid {
		t.Fatalf("channel validity = %+v", d.Chan)
	}
	requireText(t, body, "무효 채널")
	_, legend, found := strings.Cut(body, `class="muted chart-legend">긴 점선`)
	legend, _, _ = strings.Cut(legend, "</p>")
	if !found || !strings.Contains(legend, "channel-v1") || strings.Contains(legend, "무효 채널") {
		t.Fatalf("channel legend must keep its structural title: %q", legend)
	}
	poll := httptestGet(h, "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h")
	var out chartPoll
	if err := json.Unmarshal(poll.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	requireText(t, out.StatusHTML, "무효 채널")
}

func TestChartChannelValidityRequiresEveryScheduledEquityBar(t *testing.T) {
	for _, day := range []int{13, 14} {
		bars := []chartBar{
			practiceTestBar(0, "110", "95", "100"),
			practiceTestBar(1, "107", "91", "100"),
			practiceTestBar(2, "106", "92", "100"),
		}
		var pivots []autotrader.PivotRow
		for i, date := range []int{9, 12, day} { // Friday, Monday, then Tuesday or Wednesday
			bars[i].At = time.Date(2026, 1, date, 0, 0, 0, 0, time.UTC)
			bars[i].End = bars[i].At.Add(24 * time.Hour)
			if i > 0 {
				q := chartseries.Request{Market: "us", TF: "1d"}
				bars[i].Follows = chartseries.Consecutive(q, chartseries.Bar{Row: chartseries.Row{At: bars[i-1].At}},
					chartseries.Bar{Row: chartseries.Row{At: bars[i].At}})
			}
			price, kind := bars[i].HighS, "high"
			if i == 1 {
				price, kind = bars[i].LowS, "low"
			}
			pivots = append(pivots, autotrader.PivotRow{Kind: autotrader.PivotRowKind(kind), BarTime: bars[i].At, Price: &price, Currency: "USD"})
		}
		v := &chartView{Market: "us", Symbol: "XYZ", TF: "1d", Practice: &practiceView{}}
		buildChartData(v, chartInput{bars: bars, pivots: pivots, step: 24 * time.Hour, tf: "1d", now: bars[2].End})
		want := channelValid
		if day == 14 {
			want = channelUnverified
		}
		if got := v.Data.Chan; got == nil || got.Validity != want || (got.geometry != nil) != (want == channelValid) {
			t.Errorf("last session January %d: got %+v, want %s", day, got, want)
		}
	}
}

func TestPivotDimIgnoresTheFormingBar(t *testing.T) {
	bars := scaleBars(14)
	bars[13].HighS, bars[13].CloseS = "130", "130"
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		dim     bool
	}{{"forming", 30 * time.Minute, false}, {"closed", time.Hour, true}} {
		t.Run(tc.name, func(t *testing.T) {
			v := &chartView{Market: "upbit", Symbol: "KRW-BTC", TF: "1h"}
			buildChartData(v, chartInput{bars: bars, pivots: scalePivots()[:1], continuous: true,
				step: time.Hour, tf: v.TF, now: bars[13].At.Add(tc.elapsed)})
			if got := v.Data.Pivots[0].Dim; got != tc.dim {
				t.Errorf("pivot dim = %t, want %t", got, tc.dim)
			}
		})
	}
}
