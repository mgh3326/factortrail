package board

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func TestPracticeChannelFourthTouchWaitsForInsideCloseAndUsesTouchStop(t *testing.T) {
	row := predictions.PracticeRow{Kind: predictions.PracticeChannelTouch, Market: "upbit",
		Direction: "bear", CursorAt: practiceBase, Deadline: 5,
		Channel: &predictions.PracticeChannelPlan{Upper: "100", Lower: "80", Slope: "1"},
	}
	bars := []chartBar{
		practiceTestBar(0, "98", "90", "97"),
		practiceTestBar(1, "105", "99", "103"),  // fourth touch closes outside
		practiceTestBar(2, "107", "100", "102"), // closes exactly at the boundary
		practiceTestBar(3, "106", "97", "101"),  // strictly inside, risk 107-101
		practiceTestBar(4, "107", "90", "100"),  // wick stops both halves
	}
	got := observePracticeChannel(row, bars, bars[2].End)
	if got.Entry != "" || got.Event.Key != "pending" {
		t.Fatalf("early entry: %+v", got)
	}
	got = observePracticeChannel(row, bars, bars[3].End)
	if got.Entry != "101" || got.Risk != "6" || got.Target != "83" || got.First.Price != "" {
		t.Fatalf("close entry: %+v", got)
	}
	got = observePracticeChannel(row, bars, bars[4].End)
	if got.Event.Key != "stopped" || got.First.Price != "107" || got.Second.Price != "107" ||
		got.First.R != "-0.50" || got.Second.R != "-0.50" || got.R != "-1.00" {
		t.Fatalf("touch stop: %+v", got)
	}
}

func TestPracticeChannelRetestRequiresBreakCloseAndStopsOnClose(t *testing.T) {
	row := predictions.PracticeRow{Kind: predictions.PracticeChannelRetest, Market: "upbit",
		Direction: "bull", CursorAt: practiceBase, Deadline: 6,
		Channel: &predictions.PracticeChannelPlan{Upper: "100", Lower: "90", Slope: "1", Liquidity: []string{"105", "130", "120"}},
	}
	bars := []chartBar{
		practiceTestBar(0, "99", "93", "98"),
		practiceTestBar(1, "103", "98", "100"),  // wick alone is no break
		practiceTestBar(2, "106", "101", "105"), // breakout takes out liquidity at 105
		practiceTestBar(3, "112", "102", "108"), // retest fills at 103
		practiceTestBar(4, "111", "100", "104"), // wick inside, close at the boundary
		practiceTestBar(5, "111", "100", "102"), // close inside, fill at the close
	}
	if got := observePracticeChannel(row, bars, bars[2].End); got.Entry != "" {
		t.Fatalf("break candle cannot be its own retest: %+v", got)
	}
	if got := observePracticeChannel(row, bars, bars[4].End); got.Entry != "103" || got.Risk != "10" ||
		got.Target != "120" || got.Event.Key != "pending" || got.First.Price != "" {
		t.Fatalf("wick and boundary close must not stop out: %+v", got)
	}
	got := observePracticeChannel(row, bars, bars[5].End)
	if got.Event.Key != "stopped" || got.First.Price != "102" || got.Second.Price != "102" ||
		got.First.R != "-0.05" || got.Second.R != "-0.05" || got.R != "-0.10" {
		t.Fatalf("close stop: %+v", got)
	}
	bars[3].CloseS = "102" // stop on the retest candle itself after its fill
	if got := observePracticeChannel(row, bars, bars[3].End); got.Event.Key != "stopped" || !got.Event.At.Equal(bars[3].At) {
		t.Fatalf("retest-bar stop: %+v", got)
	}
	if got := observePracticeChannel(row, append(bars[:2:2], bars[3:]...), bars[5].End); got.Event.Key != "unavailable" {
		t.Fatalf("missing breakout candle: %+v", got)
	}
}

func TestPracticeChannelSavesAndRendersBothOutcomes(t *testing.T) {
	cases := []struct {
		name, kind, direction, target, firstR, entry string
		future                                       [][4]string
	}{
		{"fourth touch", predictions.PracticeChannelTouch, "bull", "102", "1.17", "88", [][4]string{
			{"88", "90", "82", "88"}, {"94", "103", "90", "101"}, {"99", "100", "88", "91"},
		}},
		{"break retest", predictions.PracticeChannelRetest, "bear", "70", "0.39", "84", [][4]string{
			{"87", "88", "83", "84"}, {"83", "85", "81", "82"}, {"81", "83", "69", "74"}, {"78", "84", "76", "78"},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			candles := [][4]string{
				{"100", "105", "96", "100"}, {"100", "106", "95", "100"}, {"100", "107", "70", "100"},
				{"100", "107", "97", "100"}, {"100", "108", "98", "100"}, {"100", "109", "92", "100"},
				{"100", "110", "95", "100"}, {"100", "108", "94", "100"}, {"100", "105", "90", "100"},
				{"99", "104", "93", "99"}, {"98", "106", "94", "98"}, {"98", "103", "93", "98"},
				{"98", "102", "91", "98"},
			}
			source := practiceChartSource{}
			for i, c := range append(candles, tc.future...) {
				at := time.Unix(practiceSlot(i), 0)
				source = append(source, chartseries.Bar{Row: chartseries.Row{At: at, Venue: "upbit", Open: c[0], High: c[1], Low: c[2], Close: c[3]},
					End: at.Add(time.Hour), Complete: true})
			}
			nowFunc = func() time.Time { return source[len(source)-1].End }
			t.Cleanup(func() { nowFunc = time.Now })
			mem := &practiceMemory{}
			handler, err := New(&fixture{}, WithChart(source), WithChartPractice(mem), WithCriteria(&boardCriteriaMemory{}))
			if err != nil {
				t.Fatal(err)
			}
			h := withOperator(handler, "op@example.com")
			replay := practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(12), 10), 0)
			page := request(t, h, http.MethodGet, replay, false, http.StatusOK)
			if d := chartJSON(t, page); d.Chan == nil || d.Chan.Validity != channelValid {
				t.Fatalf("valid channel not rendered: %+v", d.Chan)
			}
			requireText(t, page, `name="kind" value="`+tc.kind+`"`)
			save := strings.Replace(replay, "/symbol/chart?", "/symbol/chart/practice?", 1)
			form := url.Values{"kind": {tc.kind}, "direction": {tc.direction}, "deadline": {"8"}}
			r := httptest.NewRequest(http.MethodPost, save, strings.NewReader(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", "http://example.com")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != http.StatusSeeOther || len(mem.rows) != 1 || mem.rows[0].Channel == nil {
				t.Fatalf("save = %d, rows = %+v", rec.Code, mem.rows)
			}
			plan := mem.rows[0].Channel
			if plan.Slope != "-1" || plan.Upper != "104" || plan.Lower != "86" {
				t.Fatalf("frozen channel: %+v", plan)
			}
			page = request(t, h, http.MethodGet, rec.Header().Get("Location"), false, http.StatusOK)
			requireText(t, page, `data-outcome="pending"`, "concept=channel")
			rejectText(t, page, "실현 합계")
			atSave := request(t, h, http.MethodGet, practicePageLink(t, page, "현재까지 결과 확인"), false, http.StatusOK)
			requireText(t, atSave, `data-outcome="pending"`)
			result := request(t, h, http.MethodGet, practicePageLink(t, atSave, "끝으로"), false, http.StatusOK)
			requireText(t, result, `data-outcome="tp1_then_stop"`, "첫 절반 청산 "+tc.target+" · "+tc.firstR+"R",
				"둘째 절반 청산 "+tc.entry+" · 0.00R", "실현 합계 "+tc.firstR+"R")
		})
	}
}

func TestPracticeChannelRetestResolvesEntryBarLiquidityOrder(t *testing.T) {
	row := predictions.PracticeRow{Kind: predictions.PracticeChannelRetest, Market: "upbit",
		Direction: "bull", CursorAt: practiceBase, Deadline: 6,
		Channel: &predictions.PracticeChannelPlan{Upper: "100", Lower: "90", Slope: "1", Liquidity: []string{"120", "130"}},
	}
	for _, closePrice := range []string{"108", "101.5"} {
		t.Run("unknown touch order at close "+closePrice, func(t *testing.T) {
			bars := []chartBar{
				practiceTestBar(0, "99", "93", "98"),
				practiceTestBar(1, "107", "99", "105"),
				practiceTestBar(2, "121", "101", closePrice),
				practiceTestBar(3, "122", "107", "117"),
			}
			bars[2].OpenS = "108"
			for _, cutoff := range []time.Time{bars[2].End, bars[3].End} {
				got := observePracticeChannel(row, bars, cutoff)
				if got.Event.Key != "unresolved" || !got.Event.At.Equal(bars[2].At) || got.Entry != "102" ||
					got.Target != "" || got.First.Price != "" || got.Second.Price != "" || got.R != "" {
					t.Fatalf("same-bar liquidity order at %s: %+v", cutoff, got)
				}
			}
		})
	}
	t.Run("opening price consumes the first level before entry", func(t *testing.T) {
		bars := []chartBar{
			practiceTestBar(0, "99", "93", "98"),
			practiceTestBar(1, "107", "99", "105"),
			practiceTestBar(2, "122", "101", "108"),
		}
		bars[2].OpenS = "120"
		got := observePracticeChannel(row, bars, bars[2].End)
		if got.Event.Key != "pending" || got.Entry != "102" || got.Target != "130" || got.First.Price != "" {
			t.Fatalf("opening liquidity touch: %+v", got)
		}
	})
}

func TestPracticeChannelRemainderDoesNotDependOnProjectedBoundaries(t *testing.T) {
	row := predictions.PracticeRow{Kind: predictions.PracticeChannelRetest, Market: "upbit",
		Direction: "bull", CursorAt: practiceBase, Deadline: 5,
		Channel: &predictions.PracticeChannelPlan{Upper: "30", Lower: "10", Slope: "-3", Liquidity: []string{"32"}},
	}
	bars := []chartBar{
		practiceTestBar(0, "29", "11", "27"),
		practiceTestBar(1, "29", "22", "28"),
		practiceTestBar(2, "28", "24", "26"),
		practiceTestBar(3, "33", "25", "31"),
		practiceTestBar(4, "26", "24", "25"),
	}
	got := observePracticeChannel(row, bars, bars[4].End)
	if got.Event.Key != "tp1_then_stop" || got.First.Price != "32" || got.Second.Price != "24" || got.R != "0.20" {
		t.Fatalf("fixed stop after the projected channel crosses zero: %+v", got)
	}
}

func TestPracticeChannelRemainderUsesActivationPriceBeyondEntry(t *testing.T) {
	row := predictions.PracticeRow{Kind: predictions.PracticeChannelTouch, Market: "upbit",
		Direction: "bull", CursorAt: practiceBase, Deadline: 5,
		Channel: &predictions.PracticeChannelPlan{Upper: "106", Lower: "96", Slope: "-5"},
	}
	bars := []chartBar{
		practiceTestBar(0, "104", "97", "101"),
		practiceTestBar(1, "100", "90", "100"),
		practiceTestBar(2, "99", "95", "98"),
	}
	bars[2].OpenS = "97"
	got := observePracticeChannel(row, bars, bars[2].End)
	if got.Event.Key != "tp1_then_stop" || got.First.Price != "97" || got.Second.Price != "97" || got.R != "-0.30" {
		t.Fatalf("stop breached at activation: %+v", got)
	}
}

func TestPracticeChannelPreservesFirstHalfWhenRemainderOrderIsUnknown(t *testing.T) {
	row := predictions.PracticeRow{Kind: predictions.PracticeChannelTouch, Market: "upbit",
		Direction: "bull", CursorAt: practiceBase, Deadline: 5,
		Channel: &predictions.PracticeChannelPlan{Upper: "124", Lower: "94", Slope: "-2"},
	}
	bars := []chartBar{
		practiceTestBar(0, "110", "95", "100"),
		practiceTestBar(1, "112", "90", "100"),
		practiceTestBar(2, "125", "95", "115"),
		practiceTestBar(3, "97", "85", "85"),
	}
	bars[2].OpenS = "110"
	for _, cutoff := range []time.Time{bars[2].End, bars[3].End} {
		got := observePracticeChannel(row, bars, cutoff)
		if got.Event.Key != "unresolved" || !got.Event.At.Equal(bars[2].At) || got.First.Price != "120" || got.First.R != "1.00" ||
			got.Second.Price != "" || got.R != "1.00" {
			t.Fatalf("known first half and unresolved remainder at %s: %+v", cutoff, got)
		}
	}
}

func TestPracticeChannelRetestUsesOnlyTheBoundaryItTrades(t *testing.T) {
	t.Run("bull can take target after lower projection crosses zero", func(t *testing.T) {
		row := predictions.PracticeRow{Kind: predictions.PracticeChannelRetest, Market: "upbit",
			Direction: "bull", CursorAt: practiceBase, Deadline: 6,
			Channel: &predictions.PracticeChannelPlan{Upper: "30", Lower: "10", Slope: "-3", Liquidity: []string{"32"}},
		}
		bars := []chartBar{
			practiceTestBar(0, "29", "11", "27"),
			practiceTestBar(1, "29", "22", "28"),
			practiceTestBar(2, "26", "24", "25"),
			practiceTestBar(3, "28", "25", "27"),
			practiceTestBar(4, "30", "25", "29"),
			practiceTestBar(5, "33", "26", "31"),
		}
		if got := observePracticeChannel(row, bars, bars[4].End); got.Event.Key != "pending" || got.Entry != "24" || got.First.Price != "" {
			t.Fatalf("entered position before T1: %+v", got)
		}
		if got := observePracticeChannel(row, bars, bars[5].End); got.Event.Key != "pending" || got.First.Price != "32" || got.First.R != "0.20" {
			t.Fatalf("T1 on the positive side of the channel: %+v", got)
		}
	})
	t.Run("bear close stop still needs the lower boundary", func(t *testing.T) {
		row := predictions.PracticeRow{Kind: predictions.PracticeChannelRetest, Market: "upbit",
			Direction: "bear", CursorAt: practiceBase, Deadline: 6,
			Channel: &predictions.PracticeChannelPlan{Upper: "30", Lower: "10", Slope: "-3", Liquidity: []string{"0.5"}},
		}
		bars := []chartBar{
			practiceTestBar(0, "20", "11", "15"),
			practiceTestBar(1, "9", "5", "6"),
			practiceTestBar(2, "5", "2", "3"),
			practiceTestBar(3, "2", "0.7", "0.8"),
			practiceTestBar(4, "0.9", "0.4", "0.6"),
		}
		if got := observePracticeChannel(row, bars, bars[4].End); got.Event.Key != "unavailable" || !got.Event.At.Equal(bars[4].At) ||
			got.Entry != "4" || got.First.Price != "" {
			t.Fatalf("unreadable close-stop boundary: %+v", got)
		}
	})
}

func TestPracticeChannelOffersOnlyPlansReadableAtCursor(t *testing.T) {
	slope := rat(t, "-3")
	ch := channel{
		Upper: priceLine{Idx0: 0, P0: rat(t, "30"), Slope: slope},
		Lower: priceLine{Idx0: 0, P0: rat(t, "10"), Slope: slope},
		Last:  3, LastHigh: true,
	}
	data := chartData{Chan: &jChannel{geometry: &ch}}
	for i := range 5 {
		data.Bars = append(data.Bars, jBar{T: practiceSlot(i), S: "ok", H: "15", L: "5", C: "12"})
	}
	bar := practiceTestBar(4, "15", "5", "12")
	pivots := []chartseries.Pivot{
		{Kind: "high", Price: "35", At: practiceBase, ConfirmedAt: practiceBase.Add(time.Hour)},
		{Kind: "low", Price: "0.5", At: practiceBase, ConfirmedAt: practiceBase.Add(time.Hour)},
	}
	choices := channelPracticeChoices(&data, pivots, bar.End)
	if choices.Touch != nil || choices.BearRetest != nil || choices.BullRetest == nil {
		t.Fatalf("cursor choices: %+v", choices)
	}
	row := predictions.PracticeRow{Kind: predictions.PracticeChannelRetest, Market: "upbit",
		Direction: "bull", CursorAt: bar.At, Deadline: 6, Channel: choices.BullRetest}
	if got := observePracticeChannel(row, []chartBar{bar}, bar.End); got.Event.Key != "pending" {
		t.Fatalf("grader rejected offered plan: %+v", got)
	}
}

func TestPracticeChannelChoicesRequireCompleteSessionsAfterThirdTouch(t *testing.T) {
	for _, tc := range []struct {
		name        string
		missingDay  int
		wantChoices bool
	}{
		{"scheduled weekend", 0, true},
		{"missing session after confirmation", 15, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, swings, cutoff := practiceEquityChannel(t, tc.missingDay)
			got := channelPracticeChoices(data, swings, cutoff)
			if (got.Touch != nil) != tc.wantChoices || (got.BullRetest != nil) != tc.wantChoices ||
				(got.BearRetest != nil) != tc.wantChoices {
				t.Fatalf("choices across the formation-to-cursor interval: %+v", got)
			}
		})
	}
}

func TestPracticeChannelLiquidityRequiresCompleteSessionsAfterEachPivot(t *testing.T) {
	for _, tc := range []struct {
		name       string
		missingDay int
		wantLevels string
	}{
		{"scheduled weekend", 0, "130,110"},
		{"missing session after older swing but before formation", 6, "110"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, swings, cutoff := practiceEquityChannel(t, tc.missingDay)
			choices := channelPracticeChoices(data, swings, cutoff)
			if choices.BullRetest == nil {
				t.Fatal("later confirmed swing should still allow a bull retest")
			}
			if got := strings.Join(choices.BullRetest.Liquidity, ","); got != tc.wantLevels {
				t.Fatalf("frozen liquidity = %q, want %q", got, tc.wantLevels)
			}
		})
	}
}

// The old swing precedes the three channel anchors. The third anchor is
// confirmed by January 13, before the January 16 replay cursor.
func practiceEquityChannel(t *testing.T, missingDay int) (*chartData, []chartseries.Pivot, time.Time) {
	t.Helper()
	at := func(day int) time.Time { return time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC) }
	candles := []struct {
		day        int
		high, low  string
		closePrice string
	}{
		{2, "130", "60", "100"}, {5, "115", "96", "100"}, {6, "114", "96", "100"},
		{7, "110", "95", "100"}, {8, "107", "91", "100"}, {9, "106", "92", "100"},
		{12, "103", "90", "100"}, {13, "101", "89", "98"}, {14, "99", "88", "96"},
		{15, "97", "87", "94"}, {16, "95", "86", "92"},
	}
	var bars []chartBar
	q := chartseries.Request{Market: "us", TF: "1d"}
	for _, candle := range candles {
		if candle.day == missingDay {
			continue
		}
		b := practiceTestBar(0, candle.high, candle.low, candle.closePrice)
		b.At, b.End = at(candle.day), at(candle.day+1)
		if n := len(bars); n > 0 {
			previous := chartseries.Bar{Row: chartseries.Row{At: bars[n-1].At}}
			current := chartseries.Bar{Row: chartseries.Row{At: b.At}}
			b.Follows = chartseries.Consecutive(q, previous, current)
		}
		bars = append(bars, b)
	}
	early, middle, late := at(10), at(13), at(14)
	top, low, lastTop := "110", "91", "106"
	pivots := []autotrader.PivotRow{
		{Kind: "high", BarTime: at(7), Price: &top, ConfirmedAt: &early, Currency: "USD"},
		{Kind: "low", BarTime: at(8), Price: &low, ConfirmedAt: &middle, Currency: "USD"},
		{Kind: "high", BarTime: at(9), Price: &lastTop, ConfirmedAt: &late, Currency: "USD"},
	}
	swings := []chartseries.Pivot{
		{Kind: "high", Price: "130", At: at(2), ConfirmedAt: at(6)},
		{Kind: "low", Price: "60", At: at(2), ConfirmedAt: at(6)},
		{Kind: "high", Price: top, At: at(7), ConfirmedAt: early},
	}
	view := &chartView{Market: "us", Symbol: "XYZ", TF: "1d", Practice: &practiceView{}}
	cutoff := bars[len(bars)-1].End
	buildChartData(view, chartInput{bars: bars, pivots: pivots, now: cutoff, step: 24 * time.Hour, tf: "1d"})
	if ch := view.Data.Chan; ch == nil || ch.Validity != channelValid {
		t.Fatalf("three anchors need a valid formation independently of the gap: %+v", ch)
	}
	return view.Data, swings, cutoff
}
