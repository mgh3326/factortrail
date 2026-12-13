package board

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// obChartBars is the 1h KRW-BTC fixture of 2026-01-02 with a bullish order
// block: slot 2 is the bearish box candle (body 64,100,000-64,600,000, low
// 64,000,000), slot 3 the engulfing candle (closes 04:00Z).
func obChartBars() string {
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	rows := [][4]string{
		{"64300000", "64400000", "64200000", "64300000"},
		{"64500000", "64700000", "64400000", "64600000"},
		{"64600000", "64650000", "64000000", "64100000"}, // bearish box candle
		{"64090000", "64900000", "64050000", "64800000"}, // engulfing candle
		{"64800000", "64850000", "64450000", "64500000"}, // touches the box top
		{"64500000", "64600000", "64300000", "64350000"}, // touches the middle
	}
	for i := len(rows); i < 12; i++ {
		rows = append(rows, [4]string{"64450000", "64600000", "64300000", "64490000"})
	}
	var out []string
	for i, p := range rows {
		out = append(out, chartBarJSON(day.Add(time.Duration(i)*time.Hour), p[0], p[1], p[2], p[3], `,"minutes_expected":60,"minutes_present":60`))
	}
	return "[" + strings.Join(out, ",") + "]"
}

func obChartUpstream(t *testing.T) *chartUpstream {
	u := newChartUpstream(t)
	u.bars = obChartBars()
	u.pivots = "[" + strings.Join([]string{
		chartPivotRow("high", "2026-01-02T01:00:00Z", "64700000", "2026-01-02T03:00:00Z", false),
		// A later high, confirmed after the box formed: not the first target.
		chartPivotRow("high", "2026-01-02T03:00:00Z", "64900000", "2026-01-02T06:00:00Z", false),
	}, ",") + "]"
	return u
}

// obAt is the box whose box candle opens at t. The fixture's rising candles
// also make a resistance box of their own (01:00Z bull candle, engulfed at 02:00Z).
func obAt(t *testing.T, d chartData, at int64) jOB {
	t.Helper()
	for _, ob := range d.OB {
		if ob.T == at {
			return ob
		}
	}
	t.Fatalf("no box on the candle at %d in %+v", at, d.OB)
	return jOB{}
}

func TestChartCarriesTheOrderBlockInTheDataAndTheListUnderTheStatusPanel(t *testing.T) {
	h := chartHandler(t, obChartUpstream(t))
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	d := chartJSON(t, body)
	at := func(hour int) int64 { return time.Date(2026, 1, 2, hour, 0, 0, 0, time.UTC).Unix() }
	ob := obAt(t, d, at(2))
	if ob.Rule != "ob-v1" || !ob.Bull || ob.T != at(2) || ob.EngulfT != at(3) || ob.FormedT != at(4) {
		t.Errorf("ob = %+v, want bullish ob-v1 on 02:00Z engulfed at 03:00Z, formed 04:00Z", ob)
	}
	if ob.Top != "64,600,000" || ob.Bottom != "64,100,000" || ob.Stop != "64,000,000" || ob.T1 != "64,700,000" {
		t.Errorf("box %s-%s stop %s T1 %s; want 64,100,000-64,600,000 stop 64,000,000 T1 64,700,000 (the 64,900,000 high is confirmed after formation)", ob.Bottom, ob.Top, ob.Stop, ob.T1)
	}
	if len(ob.Ladder) != 3 || ob.Ladder[1].P != "64,350,000" || ob.Ladder[1].Y != 64350000 || ob.Ladder[0].Percent != 25 || ob.Ladder[2].Percent != 50 {
		t.Errorf("ladder = %+v", ob.Ladder)
	}
	if ob.State != "touched_mid" || ob.Ladder[0].TouchedT != at(4) || ob.Ladder[1].TouchedT != at(5) || ob.Ladder[2].TouchedT != 0 {
		t.Errorf("state %s, touches %d/%d/%d; want touched_mid with the top reached at 04:00Z, the middle at 05:00Z", ob.State, ob.Ladder[0].TouchedT, ob.Ladder[1].TouchedT, ob.Ladder[2].TouchedT)
	}
	if ob.ToT != d.LastT || ob.EndT != 0 || ob.Failed {
		t.Errorf("a live box runs to the last slot: to_t %d (last %d), end_t %d, failed %v", ob.ToT, d.LastT, ob.EndT, ob.Failed)
	}
	requireText(t, body,
		`class="chart-ob-toggle"`,
		`aria-label="오더블록"`,
		`<tr data-ob="bull"><th scope="row">지지</th><td>01-02 13:00 KST 형성</td><td>64,100,000 – 64,600,000</td><td>64,000,000</td><td>64,700,000</td><td>중간 진입</td><td>—</td></tr>`,
		"오더블록 후보 · ob-v1",
	)
	// The list sits in the status slot, so the poll refreshes it with the lines.
	r := httptestGet(h, "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h")
	if !strings.Contains(r.Body.String(), `data-ob=\"bull\"`) || !strings.Contains(r.Body.String(), `"ob":[{"rule":"ob-v1"`) {
		t.Errorf("the data endpoint lacks the box or the list: %.400s", r.Body.String())
	}
}

func TestChartWithoutOrderBlocksShowsNoToggleOrList(t *testing.T) {
	body := request(t, chartHandler(t, newChartUpstream(t)), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	rejectText(t, body, "chart-ob-toggle", `aria-label="오더블록"`, "오더블록 후보")
	if d := chartJSON(t, body); len(d.OB) != 0 {
		t.Errorf("ob = %+v, want none on bars without an engulfed candle", d.OB)
	}
}

func TestChartOrderBlockListShowsTheLastFiveNewestFirstAndTheDataTheLastTwenty(t *testing.T) {
	// 24 bearish-box/engulf pairs, each in its own price band so no stray pair forms.
	bars := make([]chartBar, 0, 48)
	for k := 0; k < 24; k++ {
		base := 1000 + 100*k
		mk := func(i int, o, h, l, c int) chartBar {
			return chartBar{At: obStart.Add(time.Duration(i) * time.Hour), Known: true,
				OpenS: strconv.Itoa(o), HighS: strconv.Itoa(h), LowS: strconv.Itoa(l), CloseS: strconv.Itoa(c)}
		}
		bars = append(bars,
			mk(2*k, base+10, base+12, base-4, base),
			mk(2*k+1, base-1, base+15, base-1, base+11),
		)
	}
	v := &chartView{Market: "upbit", Symbol: "KRW-BTC", TF: "1h"}
	buildChartData(v, chartInput{bars: bars, continuous: true, step: time.Hour, tf: "1h", now: obStart.Add(60 * time.Hour)})
	if got := len(v.Data.OB); got != 20 {
		t.Fatalf("ob = %d boxes, want the last 20", got)
	}
	if len(v.OBRows) != 5 {
		t.Fatalf("rows = %d, want 5", len(v.OBRows))
	}
	// Newest first: pair 23 has box 3,300-3,310, pair 19 3,100-3,110... but
	// bands are 100 apart: pair k has base 1000+100k.
	if !strings.HasPrefix(v.OBRows[0].Box, "3,300") || !strings.HasPrefix(v.OBRows[4].Box, "2,900") {
		t.Errorf("rows run %s .. %s, want 3,300 down to 2,900", v.OBRows[0].Box, v.OBRows[4].Box)
	}
}

func TestChartOrderBlockStaysDrawnAsFailedWithItsEnd(t *testing.T) {
	// The base fixture's box (bottom 64,100,000, stop 64,000,000) fails: slot 4
	// closes below the bottom before any candle touched the box.
	u := obChartUpstream(t)
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	rows := [][4]string{
		{"64300000", "64400000", "64200000", "64300000"},
		{"64500000", "64700000", "64400000", "64600000"},
		{"64600000", "64650000", "64000000", "64100000"},
		{"64090000", "64900000", "64050000", "64800000"},
		{"64800000", "64850000", "64300000", "64050000"}, // closes below 64,100,000 having touched nothing before
	}
	var out []string
	for i, p := range rows {
		out = append(out, chartBarJSON(day.Add(time.Duration(i)*time.Hour), p[0], p[1], p[2], p[3], `,"minutes_expected":60,"minutes_present":60`))
	}
	u.bars = "[" + strings.Join(out, ",") + "]"
	body := request(t, chartHandler(t, u), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	d := chartJSON(t, body)
	ob := obAt(t, d, day.Add(2*time.Hour).Unix())
	if ob.State != "invalidated" || !ob.Failed || ob.EndT != day.Add(4*time.Hour).Unix() || ob.ToT != ob.EndT {
		t.Fatalf("ob = %+v, want an invalidated box ended by the 04:00Z candle and drawn to there", ob)
	}
	requireText(t, body, "무효(진입 전 이탈) · 01-02 13:00 KST 봉")
}
