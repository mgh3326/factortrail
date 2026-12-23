package board

import (
	"context"
	"html"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/riskreward"
)

func TestRRListExactFilterAndOrder(t *testing.T) {
	// Rounded display values are identical at the cutoff.
	rows := []rrListRow{
		{Basis: "below", ratio: big.NewRat(14_999_999, 10_000_000)},
		{Basis: "unknown"},
		{Basis: "at", ratio: big.NewRat(3, 2)},
		{Basis: "above", ratio: big.NewRat(15_000_001, 10_000_000)},
	}
	for _, tc := range []struct {
		minimum, order, want string
	}{
		{"", "", "below unknown at above"},
		{"", "asc", "below at above unknown"},
		{"", "desc", "above at below unknown"},
		{"1.5", "asc", "at above"},
		{"1.5", "desc", "above at"},
		{"2", "desc", ""},
	} {
		f := rrListFilter{RRMin: tc.minimum, RRSort: tc.order}
		got := selectRRRows(append([]rrListRow(nil), rows...), f, func(row *rrListRow) *rrListRow { return row })
		var labels []string
		for _, row := range got {
			labels = append(labels, row.Basis)
		}
		if strings.Join(labels, " ") != tc.want {
			t.Errorf("%+v: got %v, want %q", f, labels, tc.want)
		}
	}
}

func TestRRListPatternLevels(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	breakAt := at.Add(time.Hour)
	r := func(n int64) *big.Rat { return big.NewRat(n, 1) }
	line := func(n int64) chartseries.DiamondLine {
		return chartseries.DiamondLine{{At: at, Price: r(n)}, {At: breakAt, Price: r(n)}}
	}
	lineLevels := &chartseries.LinePatternLevels{Upper: line(105), Lower: line(95), Height: r(10),
		Target: r(120), PivotStop: r(97), LineStop: r(95)}
	diamond := &chartseries.DiamondPriceLevels{
		UpperLeft: line(105), LowerLeft: line(95), UpperRight: line(105), LowerRight: line(95), Height: r(20),
		LongApexStop: r(90), ShortApexStop: r(110), LongTarget: r(130), ShortTarget: r(70),
	}
	for _, tc := range []struct {
		name                             string
		pattern                          chartseries.Pattern
		entry, stop, target, side, basis string
	}{
		{"cup waiting", chartseries.Pattern{Kind: chartseries.PatternCup, Neckline: r(100), Stop: r(90), MinTarget: r(120)},
			"100", "90", "120", "long", "돌파 수준 기준"},
		{"cup broken", chartseries.Pattern{Kind: chartseries.PatternCup, Neckline: r(100), Stop: r(90), MinTarget: r(120), BreakAt: breakAt},
			"103", "90", "120", "long", "마지막 마감 종가 기준"},
		{"double top", chartseries.Pattern{Kind: chartseries.PatternDoubleTop, Neckline: r(100), First: r(110), Second: r(109)},
			"100", "110", "91", "short", "돌파 수준 기준"},
		{"double bottom", chartseries.Pattern{Kind: chartseries.PatternDoubleBottom, Neckline: r(100), First: r(90), Second: r(91), ConfirmedAt: breakAt},
			"103", "90", "109", "long", "마지막 마감 종가 기준"},
		{"diamond waiting", chartseries.Pattern{Kind: chartseries.PatternDiamondTop, Diamond: diamond},
			"105", "90", "125", "long", "돌파 수준 기준"},
		{"diamond broken down", chartseries.Pattern{Kind: chartseries.PatternDiamondTop, Diamond: diamond, BreakAt: breakAt},
			"103", "110", "70", "short", "마지막 마감 종가 기준"},
		{"rectangle waiting", chartseries.Pattern{Kind: chartseries.PatternRectangle, Lines: lineLevels},
			"105", "95", "115", "long", "돌파 수준 기준"},
		{"rectangle broken up", chartseries.Pattern{Kind: chartseries.PatternRectangle, Lines: lineLevels, BreakAt: breakAt, BreakUp: true},
			"103", "97", "120", "long", "마지막 마감 종가 기준"},
		{"flag waiting down", chartseries.Pattern{Kind: chartseries.PatternFlag, FirstAt: at, MiddleAt: at, SecondAt: breakAt,
			First: r(120), Middle: r(95), Second: r(100),
			Continuation: &chartseries.ContinuationLevels{Upper: line(105), Lower: line(95), PoleLength: r(25)}},
			"95", "105", "70", "short", "돌파 수준 기준"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.pattern.FormedAt = at
			d := &chartData{}
			addPatterns(&chartView{}, d, []chartseries.Pattern{tc.pattern}, nil,
				func(slot int) time.Time { return at.Add(time.Duration(slot) * time.Hour) },
				func(time.Time) int { return 1 }, 2, "USDT", "1h")
			p := d.Patterns[0]
			last := &reference{close: r(103), text: "103", at: breakAt}
			breakout := p.neckline
			if breakout == nil && p.diamond != nil {
				breakout = nearestDiamondBoundary(p, last)
			}
			if breakout == nil && p.lines != nil {
				breakout = nearestLineBoundary(p, last)
			}
			got := patternRiskReward("binance", p, last, breakout)
			want := rrLevels{Entry: tc.entry, Stop: tc.stop, Target: tc.target, Side: tc.side}
			if got.Levels != want || got.Basis != tc.basis+" · "+tc.entry || got.Reason != "" {
				t.Fatalf("got %+v, want %+v / %s", got, want, tc.basis)
			}
		})
	}
}

func TestRRListZoneLevels(t *testing.T) {
	exact := func(s string) *big.Rat { price, _ := new(big.Rat).SetString(s); return price }
	at := time.Unix(100, 0)
	bull := zone{Market: "binance", Bull: true, zoneEdges: zoneEdges{exact("100.00000001"), exact("90.12345678")}, CloseAt: at}
	bear := zone{Market: "binance", zoneEdges: zoneEdges{exact("130"), exact("120")}, CloseAt: at}
	data := &chartData{Decimals: 8, Pivots: []jPivot{
		{Kind: "high", P: "104", T: 90, InWindow: true, Provisional: true},
		{Kind: "high", P: "105", T: 90, InWindow: true, Dim: true},
		{Kind: "high", P: "106", T: 101, InWindow: true},
		{Kind: "high", P: "110", T: 90, InWindow: true},
		{Kind: "low", P: "95", T: 90, InWindow: true},
	}}
	for _, tc := range []struct {
		name   string
		z      zone
		open   []zone
		chart  *chartData
		want   rrLevels
		reason string
	}{
		{"exact long with nearer swing", bull, []zone{bull, bear}, data,
			rrLevels{Side: "long", Entry: "100.00000001", Stop: "90.12345677", Target: "110"}, ""},
		{"short with nearer box", bear, []zone{bull, bear}, data,
			rrLevels{Side: "short", Entry: "120", Stop: "130.00000001", Target: "100.00000001"}, ""},
		{"open opposite box without swing", bull, []zone{bull, bear}, &chartData{Decimals: 8},
			rrLevels{Side: "long", Entry: "100.00000001", Stop: "90.12345677", Target: "120"}, ""},
		{"no target", bull, []zone{bull}, &chartData{Decimals: 8},
			rrLevels{Side: "long", Entry: "100.00000001", Stop: "90.12345677"}, "1차 목표가를 확인할 수 없습니다."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := zoneRiskReward(tc.z, tc.open, tc.chart)
			if got.Levels != tc.want || got.Reason != tc.reason || (got.ratio == nil) != (tc.reason != "") {
				t.Fatalf("got %+v, want %+v / %s", got, tc.want, tc.reason)
			}
		})
	}
}

func TestRRListPatternsRenderAndPrefill(t *testing.T) {
	h, srv, _, _ := binanceZones(t)
	at := zoneStart.Add(time.Hour)
	levels := rrLevels{Side: "long", Stop: "90", Target: "120", Target2: "130"}
	p := jPattern{Kind: chartseries.PatternCup, State: chartseries.PatWaitingBreakout,
		FormedT: at.Unix(), Neck: "100", neckline: big.NewRat(100, 1), listLevels: levels}
	d := &chartData{Currency: "USDT", StepSec: 3600, Patterns: []jPattern{p}, Bars: []jBar{{
		T: at.Unix(), end: at.Add(time.Hour), follows: true, S: "ok", O: "99", H: "99", L: "98", C: "99",
	}}}
	rows, _ := openPatterns(d, patternCandidate{Market: "binance", Symbol: "BTCUSDT", TF: "1h"}, newestClose(d), at.Add(time.Hour))
	_, err := srv.patterns.scans.Get(context.Background(), patternGroup{"binance", "1h"}, func(context.Context) (patternScan, error) {
		return patternScan{Patterns: rows, ReadAt: at}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	base := "/patterns?market=binance&tf=1h"
	body := request(t, h, "GET", base+"&rr_min=1.5&rr_sort=desc", false, http.StatusOK)
	requireText(t, body, "손익비 ≥", "손익분기 승률", "1.926829", "33.333333%", "돌파 수준 기준", `value="1.5" selected`)
	row := newPatternRow(rows[0])
	requireText(t, body, strings.ReplaceAll(row.RRURL, "&", "&amp;"))
	filtered := request(t, h, "GET", base+"&rr_min=2", false, http.StatusOK)
	rejectText(t, filtered, "차트에서 손익비 보기")
	chartURL, _, _ := strings.Cut(row.RRURL, "#")
	prefill := request(t, h, "GET", chartURL, true, http.StatusOK)
	requireText(t, prefill, `id="risk-reward"`, "data-rr-prefilled", `name="rr_entry" value="100"`,
		`name="stop" value="90"`, `name="target" value="120"`, `name="target2" value="130"`)
}

func TestRRListZonesRenderFilterAndSizing(t *testing.T) {
	h, _, _, _ := binanceZones(t)
	h = withOperator(h, "size@example.com")
	q := "/zones?market=binance&rr_min=1.5&rr_sort=desc"
	form := url.Values{"rr_account": {"10000"}, "rr_currency": {"USDT"}, "rr_percent": {"1.25"}}
	rec := postChart(h, q, form, false, sameOriginHeader)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("sizing response: %d / %s", rec.Code, rec.Header().Get("Cache-Control"))
	}
	body := rec.Body.String()
	requireText(t, body, "손익분기 승률", "1.822014", "1.78291", "25.311203%", "진입 97.6 · 손절 98.21 · 목표 95.8",
		"146.37002341", `name="rr_account" inputmode="decimal" size="12" maxlength="80" value="10000"`,
		`data-rr-valid-percent="true"`, `data-rr-key="`)
	if strings.Index(body, "1.822014") >= strings.Index(body, "1.78291") {
		t.Fatal("zones were not sorted by descending net ratio")
	}
	rejectText(t, body, "1차 목표가를 확인할 수 없습니다.", "size@example.com")
	if rec := postChart(h, q, form, false, "https://outside.example"); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-origin sizing was accepted: %d", rec.Code)
	}
	form.Set("rr_percent", "101")
	bad := postChart(h, q, form, false, sameOriginHeader)
	requireText(t, bad.Body.String(), rrReasonText[riskreward.InvalidPercent], "1.822014")
	rejectText(t, bad.Body.String(), "146.37002341")
}

func TestRRListPlanShortPrefillUsesAdverseLadderPrice(t *testing.T) {
	p := predictions.PlanRow{Symbol: "UPBIT:BTCKRW", TF: "1h", Side: "short",
		EntryLow: "98", EntryHigh: "105", Stop: "110", Targets: []string{"80", "70"},
		Ladder: []predictions.LadderLevel{{Price: "104", Weight: "0.5"}, {Price: "100", Weight: "0.5"}}}
	got, link := planRiskReward(p)
	if got.Levels != (rrLevels{Side: "short", Entry: "100", Stop: "110", Target: "80", Target2: "70"}) ||
		got.Ratio != "1.955665" || got.BreakEven != "33.333333%" {
		t.Fatalf("unexpected plan result: %+v", got)
	}
	u, err := url.Parse(link)
	if err != nil || u.Query().Get("symbol") != "KRW-BTC" || u.Query().Get("rr_entry") != "100" ||
		u.Query().Get("rr_target2") != "70" || u.Fragment != "risk-reward" {
		t.Fatalf("invalid chart link: %q, %v", link, err)
	}
}

func TestRRListPlansRenderSortAndClosedReason(t *testing.T) {
	row := btcPlans()[0]
	row.EntryLow, row.EntryHigh, row.Stop = "95", "100", "90"
	row.Ladder = []predictions.LadderLevel{{Price: "99", Weight: "1"}}
	row.Targets = []string{"120", "130"}
	high, invalid := row, row
	high.ID, high.Targets = 5, []string{"140"}
	invalid.ID, invalid.Stop = 6, "110"
	h := plansHandler(t, &fakePlans{rows: []predictions.PlanRow{row, invalid, high}}, mapBars{})
	base := "/plans?record_mode=live&author_kind=analyst&rr_sort=desc"
	body := request(t, h, "GET", base, false, http.StatusOK)
	table := section(t, body, "매매 계획 손익비")
	requireText(t, table, `href="#plan-5"`, `href="#plan-4"`, `href="#plan-6"`,
		"손절가는 매수 진입가 아래, 매도 진입가 위에 있어야 합니다.",
		"2.24412", "30%", "rr_entry=99&amp;rr_side=long&amp;rr_stop=90&amp;rr_target=120")
	if strings.Index(table, `href="#plan-5"`) > strings.Index(table, `href="#plan-4"`) ||
		strings.Index(table, `href="#plan-4"`) > strings.Index(table, `href="#plan-6"`) {
		t.Fatal("plans are not sorted by net ratio with invalid rows last")
	}
	filtered := request(t, h, "GET", base+"&rr_min=3", false, http.StatusOK)
	requireText(t, filtered, `href="#plan-5"`, "작성자별 집계", "rr_min=3")
	rejectText(t, filtered, `id="plan-4"`, `id="plan-6"`)
	request(t, h, "GET", "/plans?rr_min=1.1", false, http.StatusNotFound)
}

func TestRRPlanUnsupportedTimeframesOpenPrefilledChart(t *testing.T) {
	for _, tf := range []string{"15m", "4h"} {
		t.Run(tf, func(t *testing.T) {
			p := btcPlans()[0]
			p.Symbol, p.TF = "UPBIT:BTCKRW", tf
			h := chartHandler(t, newChartUpstream(t), WithTradePlans(&fakePlans{rows: []predictions.PlanRow{p}}, mapBars{}))
			body := request(t, h, http.MethodGet, "/plans", false, http.StatusOK)
			match := regexp.MustCompile(`href="([^"]+)">차트에서 손익비 보기</a>`).FindStringSubmatch(body)
			if len(match) != 2 {
				t.Fatal("missing risk/reward chart link")
			}
			path, _, _ := strings.Cut(html.UnescapeString(match[1]), "#")
			chart := request(t, h, http.MethodGet, path, true, http.StatusOK)
			requireText(t, chart, `data-rr-prefilled`, `name="rr_entry" value="45678.98"`, `name="stop" value="44000"`, `name="target" value="48000"`)
		})
	}
}

func TestRRListSizingUsesOnlyMatchingQuoteCurrency(t *testing.T) {
	a := btcPlans()[0]
	a.EntryLow, a.EntryHigh, a.Stop, a.Targets = "100", "100", "90", []string{"120"}
	b, c := a, a
	b.ID, b.Symbol = 5, "UPBIT:BTCKRW"
	c.ID, c.Symbol = 6, "BINANCE:BTCFDUSD"
	h := plansHandler(t, &fakePlans{rows: []predictions.PlanRow{a, b, c}}, mapBars{})
	r := postChart(h, "/plans", url.Values{"rr_account": {"10000"}, "rr_currency": {"USDT"}, "rr_percent": {"1"}}, false, sameOriginHeader)
	if r.Code != http.StatusOK {
		t.Fatalf("sizing response: %d", r.Code)
	}
	body := section(t, r.Body.String(), "매매 계획 손익비")
	requireText(t, body, "9.75609756", "UPBIT:BTCKRW", "BINANCE:BTCFDUSD")
	if strings.Count(body, "9.75609756") != 1 {
		t.Fatal("the USDT balance sized more than one plan")
	}
	rejectText(t, body, "9.85221674")
}

func TestRRListPendingDiamondKeepsExactRatioAndSize(t *testing.T) {
	entry := big.NewRat(302, 3)
	last := &reference{close: big.NewRat(100, 1), text: "100", at: time.Unix(100, 0)}
	d := &chartseries.DiamondPriceLevels{
		UpperRight: chartseries.DiamondLine{{At: last.at, Price: entry}, {At: last.at.Add(time.Hour), Price: entry}},
		Height:     big.NewRat(1117, 100), LongApexStop: big.NewRat(90, 1),
	}
	row := patternRiskReward("binance", jPattern{diamond: d}, last, entry)
	rows := selectRRRows([]rrListRow{row}, rrListFilter{RRMin: "1"}, func(r *rrListRow) *rrListRow { return r })
	if len(rows) != 1 || row.ratio.Cmp(big.NewRat(1, 1)) != 0 {
		t.Errorf("net ratio %v should qualify at the inclusive minimum of 1", row.ratio)
	}
	row.size(rrListBudget{Account: "3275.5", Currency: "USDT", Percent: "1"})
	if row.Quantity != "3" {
		t.Errorf("quantity = %q, want 3 lots at the exact risk budget", row.Quantity)
	}
}

func TestRRListPendingContinuationStopUsesDetectorSecondAnchor(t *testing.T) {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var bars []chartseries.Bar
	add := func(high, low, close int) {
		slot := len(bars)
		at := base.Add(time.Duration(slot) * time.Hour)
		bars = append(bars, chartseries.Bar{
			Row: chartseries.Row{At: at, Open: "1", High: strconv.Itoa(high), Low: strconv.Itoa(low),
				Close: strconv.Itoa(close), Volume: "1", Venue: "upbit"},
			End: at.Add(time.Hour), Complete: true,
		})
	}
	for range 21 {
		add(101, 99, 100)
	}
	for close := 105; close <= 130; close += 5 {
		add(close+1, close-1, close)
	}
	add(129, 123, 127)
	add(127, 121, 125)
	add(134, 123, 132)
	add(134, 122, 133)
	add(162, 131, 160)

	pats := chartseries.DetectPatterns(base.Add(29*time.Hour), bars, nil)
	var flag *chartseries.Pattern
	for i := range pats {
		if pats[i].Kind == chartseries.PatternFlag && pats[i].Continuation != nil && pats[i].Second == nil {
			flag = &pats[i]
			break
		}
	}
	if flag == nil || flag.SecondAt.IsZero() {
		t.Fatalf("detector produced no pending flag with a second anchor time: %+v", pats)
	}
	slotTime := func(slot int) time.Time { return base.Add(time.Duration(slot) * time.Hour) }
	build := func(p chartseries.Pattern) jPattern {
		d := &chartData{}
		addPatterns(&chartView{}, d, []chartseries.Pattern{p}, nil, slotTime, func(time.Time) int { return 1 }, len(bars), "USDT", "1h")
		return d.Patterns[0]
	}
	last := &reference{close: big.NewRat(133, 1), text: "133", at: flag.SecondAt.Add(time.Hour)}
	row := patternRiskReward("binance", build(*flag), last, build(*flag).neckline)
	if row.Levels.Stop != "121" || row.Levels.Entry != "127" || row.Levels.Target != "157" {
		t.Fatalf("pending flag levels = %+v, want stop at the detector's second anchor 121", row.Levels)
	}
	if row.ratio == nil || row.ratio.Cmp(big.NewRat(1, 1)) < 0 {
		t.Fatalf("ratio = %v, want at least 1", row.ratio)
	}
	rows := selectRRRows([]rrListRow{row}, rrListFilter{RRMin: "1"}, func(r *rrListRow) *rrListRow { return r })
	if len(rows) != 1 {
		t.Fatal("pending flag ratio at least 1 was dropped by the inclusive minimum filter")
	}

	noTime := *flag
	noTime.SecondAt = time.Time{}
	without := build(noTime)
	row = patternRiskReward("binance", without, last, without.neckline)
	if row.Levels.Stop != "" || row.Reason != rrReasonText[riskreward.InvalidStop] {
		t.Fatalf("stop without a second anchor = %+v / %q, want no stop", row.Levels.Stop, row.Reason)
	}
}

func TestRRListPendingDiamondChartLinkKeepsExactPrices(t *testing.T) {
	entry := big.NewRat(302, 3)
	last := &reference{close: big.NewRat(100, 1), text: "100", at: time.Unix(100, 0)}
	d := &chartseries.DiamondPriceLevels{
		UpperRight: chartseries.DiamondLine{{At: last.at, Price: entry}, {At: last.at.Add(time.Hour), Price: entry}},
		Height:     big.NewRat(1117, 100), LongApexStop: big.NewRat(90, 1),
	}
	pattern := jPattern{diamond: d}
	row := patternRiskReward("binance", pattern, last, entry)
	listRow := newPatternRow(patternCandidate{Market: "binance", Symbol: "BTCUSDT", TF: "1h", Pattern: pattern, RR: row})
	u, err := url.Parse(listRow.RRURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("rr_entry") != "100.666666666667" || q.Get("rr_entry_exact") != "302/3" ||
		q.Get("rr_stop_exact") != "" || q.Get("rr_target_exact") != "33551/300" {
		t.Fatalf("chart link does not carry the exact pending diamond prices: %s", listRow.RRURL)
	}
	hBinance, _, _, _ := binanceZones(t)
	chartPath, _, _ := strings.Cut(listRow.RRURL, "#")
	chart := request(t, hBinance, http.MethodGet, chartPath, false, http.StatusOK)
	requireText(t, chart, "data-rr-prefilled", `name="rr_entry" value="100.666666666667"`,
		`name="rr_entry_exact" value="302/3"`, `name="rr_target_exact" value="33551/300"`)
	form := url.Values{
		"market": {"binance"}, "side": {q.Get("rr_side")}, "rr_entry": {q.Get("rr_entry")}, "stop": {q.Get("rr_stop")},
		"target": {q.Get("rr_target")}, "target2": {q.Get("rr_target2")},
		"rr_account": {"3275.5"}, "rr_percent": {"1"},
	}
	for _, key := range []string{"rr_entry_exact", "rr_stop_exact", "rr_target_exact", "rr_target2_exact"} {
		if value := q.Get(key); value != "" {
			form.Set(key, value)
		}
	}
	h := chartHandler(t, newChartUpstream(t))
	rec := postChart(h, "/symbol/chart/risk-reward", form, false, sameOriginHeader)
	requireText(t, rec.Body.String(), "수량 3 ·")
	rejectText(t, rec.Body.String(), "수량 2.99999999")

	form.Set("rr_entry", "100")
	out, reason := riskreward.Calculate(riskreward.Input{
		Market: "binance", Side: "long", Entry: "100", Stop: q.Get("rr_stop"),
		Targets: []string{q.Get("rr_target")}, Account: "3275.5", RiskPercent: "1",
	})
	if reason != "" {
		t.Fatal(reason)
	}
	rec = postChart(h, "/symbol/chart/risk-reward", form, false, sameOriginHeader)
	requireText(t, rec.Body.String(), "수량 "+exactDecimal(out.Quantity))

	for _, bad := range []string{"1/0", strings.Repeat("1", 41) + "/3", "302/3/4"} {
		badForm := form.Clone()
		badForm.Set("rr_entry", q.Get("rr_entry"))
		badForm.Set("rr_entry_exact", bad)
		rec = postChart(h, "/symbol/chart/risk-reward", badForm, false, sameOriginHeader)
		requireText(t, rec.Body.String(), rrReasonText[riskreward.InvalidEntry])
		rejectText(t, rec.Body.String(), "data-rr-target")
	}
	typed := form.Clone()
	typed.Del("rr_entry_exact")
	typed.Set("rr_entry", "302/3")
	rec = postChart(h, "/symbol/chart/risk-reward", typed, false, sameOriginHeader)
	requireText(t, rec.Body.String(), rrReasonText[riskreward.InvalidEntry])
	rejectText(t, rec.Body.String(), "data-rr-target")
}
