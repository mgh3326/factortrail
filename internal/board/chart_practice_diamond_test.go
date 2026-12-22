package board

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func diamondPracticeFixture(t *testing.T, mirror, flatPrior bool) (http.Handler, *practiceMemory, practiceChartSource) {
	t.Helper()
	var source practiceChartSource
	for i := 0; i <= 22; i++ {
		open, high, low, closePrice := 106, 110, 102, 106
		switch i {
		case 2:
			high = 112
		case 5:
			low = 96
		case 8:
			high = 116
			if flatPrior {
				high = 112
			}
		case 11:
			low = 99
			if flatPrior {
				low = 96
			}
		case 14:
			open, high, low, closePrice = 110, 112, 106, 110
		case 15:
			high = 130
		case 16:
			low = 90
		case 17:
			high = 124
		case 18:
			low = 100
		case 19:
			open, high, low, closePrice = 115, 123, 105, 118 // touches, then closes on the line
		case 20:
			open, high, low, closePrice = 118, 127, 92, 120 // wick before entry is ignored
		case 21:
			open, high, low, closePrice = 117, 124, 99, 114
		case 22:
			open, high, low, closePrice = 120, 160, 119, 158
		}
		if mirror {
			open, high, low, closePrice = 220-open, 220-low, 220-high, 220-closePrice
		}
		at := time.Unix(practiceSlot(i), 0)
		source = append(source, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: "upbit", Open: strconv.Itoa(open), High: strconv.Itoa(high),
				Low: strconv.Itoa(low), Close: strconv.Itoa(closePrice)},
			End: at.Add(time.Hour), Complete: true,
		})
	}
	nowFunc = func() time.Time { return source[len(source)-1].End }
	t.Cleanup(func() { nowFunc = time.Now })
	mem := &practiceMemory{}
	h, err := New(&fixture{}, WithChart(source), WithChartPractice(mem))
	if err != nil {
		t.Fatal(err)
	}
	return withOperator(h, "op@example.com"), mem, source
}

func diamondPracticePost(h http.Handler, cursor int, form url.Values) *httptest.ResponseRecorder {
	action := strings.Replace(diamondPracticeURL(cursor), "/symbol/chart?", "/symbol/chart/practice?", 1)
	r := httptest.NewRequest(http.MethodPost, action, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func diamondPracticeURL(cursor int) string {
	return practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(cursor), 10), 0)
}

func diamondPracticeForm(mirror bool) url.Values {
	direction := "bull"
	high, low, lowerHigh, higherLow := 15, 16, 17, 18
	if mirror {
		direction = "bear"
		high, low, lowerHigh, higherLow = low, high, higherLow, lowerHigh
	}
	form := url.Values{"kind": {"diamond"}, "direction": {direction}, "deadline": {"3"}}
	if direction == "bull" {
		form.Set("rr_entry", "101")
		form.Set("rr_stop", "90")
		form.Set("rr_target", "120")
	} else {
		form.Set("rr_entry", "99")
		form.Set("rr_stop", "110")
		form.Set("rr_target", "80")
	}
	for name, slot := range map[string]int{
		"start": 14, "high": high, "low": low, "lower_high": lowerHigh, "higher_low": higherLow,
	} {
		form.Set("diamond_"+name+"_t", strconv.FormatInt(practiceSlot(slot), 10))
	}
	return form
}

func TestPracticeDiamondPreviewSaveAndReplay(t *testing.T) {
	for _, tc := range []struct {
		name             string
		mirror           bool
		preview, outcome []string
	}{
		{"top", false, []string{"다이아몬드 천장", "좌상단 110 → 130", "우상단 130 → 124", "좌하단 110 → 90",
			"우하단 90 → 100", "높이 40", "목표 돌파 종가 + 40", "반대 꼭짓점 손절 90", "최근 스윙 손절 100"},
			[]string{"돌파 종가 진입 120", "목표 160", "반대 꼭짓점 손절 90 · 목표 먼저 도달", "최근 스윙 손절 100 · 손절"}},
		{"bottom", true, []string{"다이아몬드 바닥", "좌상단 110 → 130", "우상단 130 → 120", "좌하단 110 → 90",
			"우하단 90 → 96", "높이 40", "목표 돌파 종가 − 40", "반대 꼭짓점 손절 130", "최근 스윙 손절 120"},
			[]string{"돌파 종가 진입 100", "목표 60", "반대 꼭짓점 손절 130 · 목표 먼저 도달", "최근 스윙 손절 120 · 손절"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, mem, _ := diamondPracticeFixture(t, tc.mirror, false)
			form := diamondPracticeForm(tc.mirror)
			if invalid := diamondPracticePost(h, 17, form); invalid.Code != 422 {
				t.Fatalf("future anchor status = %d", invalid.Code)
			}
			rec := diamondPracticePost(h, 19, form)
			if rec.Code != 200 || len(mem.rows) != 0 {
				t.Fatalf("preview status = %d, rows = %d", rec.Code, len(mem.rows))
			}
			body := rec.Body.String()
			requireText(t, html.UnescapeString(body), tc.preview...)
			match := regexp.MustCompile(`name="diamond_confirm" value="([a-f0-9]+)"`).FindStringSubmatch(body)
			if len(match) != 2 || strings.Count(body, "data-practice-line") != 4 {
				t.Fatal("expected confirmation and four plotted segments")
			}
			form.Set("diamond_confirm", match[1])
			dir := form.Get("direction")
			other := "bear"
			if dir == "bear" {
				other = "bull"
			}
			form.Set("direction", other)
			if other == "bull" {
				form.Set("rr_entry", "101")
				form.Set("rr_stop", "90")
				form.Set("rr_target", "120")
			} else {
				form.Set("rr_entry", "99")
				form.Set("rr_stop", "110")
				form.Set("rr_target", "80")
			}
			if changed := diamondPracticePost(h, 19, form); changed.Code != 200 || len(mem.rows) != 0 {
				t.Fatal("changing direction must invalidate confirmation")
			}
			form.Set("direction", dir)
			if dir == "bull" {
				form.Set("rr_entry", "101")
				form.Set("rr_stop", "90")
				form.Set("rr_target", "120")
			} else {
				form.Set("rr_entry", "99")
				form.Set("rr_stop", "110")
				form.Set("rr_target", "80")
			}
			if saved := diamondPracticePost(h, 19, form); saved.Code != 303 || len(mem.rows) != 1 || mem.rows[0].Diamond == nil {
				t.Fatalf("save status = %d, rows = %+v", saved.Code, mem.rows)
			}
			pending := request(t, h, "GET", diamondPracticeURL(19), false, 200)
			if strings.Contains(pending, "돌파 종가 진입") {
				t.Fatal("preview wick or equality became an entry before the breakout")
			}
			body = request(t, h, "GET", diamondPracticeURL(22), false, 200)
			requireText(t, body, tc.outcome...)
			requireText(t, body, practiceTime(time.Unix(practiceSlot(21), 0)),
				"진입 후 2봉 · 최대 역행폭 21 · 경계 복귀 예",
				"진입 후 1봉 · 최대 역행폭 20 · 경계 복귀 예")
		})
	}
}

func TestRRRecordDiamondIgnoresBarrierBeforeBreakoutEntry(t *testing.T) {
	h, _, all := diamondPracticeFixture(t, false, false)
	_ = h
	bars := all[:21] // through the close-confirmation bar, before any post-entry exit
	nowFunc = func() time.Time { return bars[len(bars)-1].End }
	points := func(i int, price string) predictions.PracticeDiamondPoint {
		return predictions.PracticeDiamondPoint{At: bars[i].At, Price: price}
	}
	row := predictions.PracticeRow{
		Market: "upbit", Symbol: "KRW-BTC", TF: "1h", Kind: predictions.PracticeDiamond,
		Direction: "bull", RRSide: "long", RREntry: "101", RRStop: "90", RRTarget: "120",
		Deadline: 2, CursorAt: bars[18].At,
		Diamond: &predictions.PracticeDiamondAnchors{
			Start: points(14, "110"), High: points(15, "130"), Low: points(16, "90"),
			LowerHigh: points(17, "124"), HigherLow: points(18, "100"),
		},
	}
	s := server{chart: bars}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	history := s.practiceHistory(req.Context(), row, nowFunc())
	observed := observePractice(row, history, nowFunc(), false)
	if observed.Diamond == nil || observed.Diamond.Entry.Key != "filled" {
		t.Fatalf("test did not reach the breakout fill: outcome=%+v", observed)
	}
	status, exit := rrPracticeOutcome(s, req, row)
	if status != "진행 중" || exit != "" {
		t.Fatalf("barrier touched before breakout was treated as a trade: status=%q exit=%q", status, exit)
	}
}

func TestRRRecordCupIgnoresStopBeforeBreakoutFill(t *testing.T) {
	base := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return base.Add(3 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	bar := func(hour int, high, low string) chartseries.Bar {
		at := base.Add(time.Duration(hour) * time.Hour)
		return chartseries.Bar{Row: chartseries.Row{At: at, Venue: "upbit", Open: "95", High: high, Low: low, Close: "95"}, End: at.Add(time.Hour), Complete: true}
	}
	row := predictions.PracticeRow{
		Market: "upbit", Symbol: "KRW-BTC", TF: "1h", Kind: "cup_handle", Direction: "bull",
		RRSide: "long", RREntry: "100", RRStop: "90", RRTarget: "120", Deadline: 2, CursorAt: base,
		Cup: &predictions.PracticeCupAnchors{
			LeftAt: base.Add(-4 * time.Hour), BottomAt: base.Add(-3 * time.Hour),
			RightAt: base.Add(-2 * time.Hour), HandleAt: base.Add(-time.Hour),
			Left: "100", Bottom: "80", Right: "100", Handle: "90",
		},
	}
	s := server{chart: practiceChartSource{bar(0, "99", "95"), bar(1, "99", "80"), bar(2, "99", "95")}}
	status, exit := rrPracticeOutcome(s, httptest.NewRequest(http.MethodGet, "/", nil), row)
	if status != "진행 중" || exit != "" {
		t.Fatalf("stop before breakout fill was treated as a trade: status=%q exit=%q", status, exit)
	}
}

func TestPracticeDiamondRejectsBroadeningAndMissingTrend(t *testing.T) {
	for _, broadeningOnly := range []bool{false, true} {
		h, mem, bars := diamondPracticeFixture(t, false, true)
		if broadeningOnly {
			bars[17].High, bars[18].Low = "134", "86"
		}
		rec := diamondPracticePost(h, 18, diamondPracticeForm(false))
		if rec.Code != 422 || len(mem.rows) != 0 || strings.Contains(rec.Body.String(), "data-practice-line") {
			t.Fatalf("broadening = %t: status = %d, rows = %d", broadeningOnly, rec.Code, len(mem.rows))
		}
	}
}

func diamondContractBars(mirror bool, post [][3]string, low, higherLow, lowerHigh string, deadline int) ([]chartBar, predictions.PracticeRow) {
	lowValue, _ := strconv.Atoi(low)
	apexHigh := strconv.Itoa(lowValue + 40)
	flip := func(value string) string {
		n, _ := strconv.Atoi(value)
		return strconv.Itoa(220 - n)
	}
	bars := []chartBar{
		practiceTestBar(0, "114", "107", "110"),
		practiceTestBar(1, apexHigh, "106", "110"),
		practiceTestBar(2, "114", low, "105"),
		practiceTestBar(3, lowerHigh, "95", lowerHigh),
		practiceTestBar(4, "112", higherLow, "108"),
		practiceTestBar(5, "99", "96", "98"),
	}
	for i, p := range post {
		bars = append(bars, practiceTestBar(6+i, p[0], p[1], p[2]))
	}
	// A stop on the wrong side of the entry needs the second contracting swing to
	// come after the entry bar, which the save form cannot store. These rows keep
	// the invalid-risk handling covered.
	lowerHighAt, higherLowAt := practiceBase.Add(4*time.Hour), practiceBase.Add(8*time.Hour)
	var anchors *predictions.PracticeDiamondAnchors
	direction, side, rrEntry, rrStop, rrTarget := "bull", "long", "98", "90", "138"
	if mirror {
		for i := range bars {
			bar := &bars[i]
			bar.OpenS, bar.HighS, bar.LowS, bar.CloseS =
				flip(bar.OpenS), flip(bar.LowS), flip(bar.HighS), flip(bar.CloseS)
		}
		anchors = &predictions.PracticeDiamondAnchors{
			Start:     predictions.PracticeDiamondPoint{At: bars[0].At, Price: flip("110")},
			High:      predictions.PracticeDiamondPoint{At: bars[2].At, Price: flip(low)},
			Low:       predictions.PracticeDiamondPoint{At: bars[1].At, Price: flip(apexHigh)},
			LowerHigh: predictions.PracticeDiamondPoint{At: higherLowAt, Price: flip(higherLow)},
			HigherLow: predictions.PracticeDiamondPoint{At: lowerHighAt, Price: flip(lowerHigh)},
		}
		direction, side, rrEntry, rrStop, rrTarget = "bear", "short", "122", "130", "82"
	} else {
		anchors = &predictions.PracticeDiamondAnchors{
			Start:     predictions.PracticeDiamondPoint{At: bars[0].At, Price: "110"},
			High:      predictions.PracticeDiamondPoint{At: bars[1].At, Price: apexHigh},
			Low:       predictions.PracticeDiamondPoint{At: bars[2].At, Price: low},
			LowerHigh: predictions.PracticeDiamondPoint{At: lowerHighAt, Price: lowerHigh},
			HigherLow: predictions.PracticeDiamondPoint{At: higherLowAt, Price: higherLow},
		}
	}
	row := predictions.PracticeRow{
		Market: "upbit", Symbol: "KRW-BTC", TF: "1h", Kind: predictions.PracticeDiamond,
		Direction: direction, RRSide: side, RREntry: rrEntry, RRStop: rrStop, RRTarget: rrTarget,
		Deadline: deadline, CursorAt: bars[4].At, Diamond: anchors,
	}
	return bars, row
}

func diamondContractSource(bars []chartBar) practiceChartSource {
	source := make(practiceChartSource, len(bars))
	for i, bar := range bars {
		source[i] = chartseries.Bar{
			Row: chartseries.Row{At: bar.At, Venue: "upbit", Open: bar.OpenS, High: bar.HighS,
				Low: bar.LowS, Close: bar.CloseS},
			End: bar.End, Complete: true,
		}
	}
	return source
}

func diamondContractPage(t *testing.T, bars []chartBar, row predictions.PracticeRow, cursor int) string {
	t.Helper()
	nowFunc = func() time.Time { return bars[len(bars)-1].End }
	t.Cleanup(func() { nowFunc = time.Now })
	row.OwnerEmail, row.ID, row.SavedAt = "op@example.com", 1, bars[0].At
	mem := &practiceMemory{rows: []predictions.PracticeRow{row}}
	h, err := New(&fixture{}, WithChart(diamondContractSource(bars)), WithChartPractice(mem))
	if err != nil {
		t.Fatal(err)
	}
	return request(t, withOperator(h, "op@example.com"), "GET", diamondPracticeURL(cursor), false, http.StatusOK)
}

func TestPracticeDiamondExcludesInvalidRiskVariant(t *testing.T) {
	cases := []struct {
		name      string
		mirror    bool
		post      [][3]string
		deadline  int
		resultKey string
		validKey  string
		record    string
		exit      string
	}{
		{"top target reached", false, [][3]string{{"101", "99", "100"}, {"140", "101", "138"}}, 3, "evaluation_complete", "target_first", "목표", "138"},
		{"top neither reached", false, [][3]string{{"101", "99", "100"}, {"120", "99", "110"}}, 3, "deadline_exit", "deadline_exit", "진행 중", ""},
		{"bottom target reached", true, [][3]string{{"101", "99", "100"}, {"140", "101", "138"}}, 3, "evaluation_complete", "target_first", "목표", "82"},
		{"bottom neither reached", true, [][3]string{{"101", "99", "100"}, {"120", "99", "110"}}, 3, "deadline_exit", "deadline_exit", "진행 중", ""},
		{"top valid stop", false, [][3]string{{"99", "89", "95"}}, 2, "evaluation_complete", "stopped", "손절", "90"},
		{"bottom valid stop", true, [][3]string{{"99", "89", "95"}}, 2, "evaluation_complete", "stopped", "손절", "130"},
		{"top stop and target in one bar", false, [][3]string{{"140", "89", "95"}}, 2, "evaluation_complete", "unresolved", "순서 불명", ""},
		{"bottom stop and target in one bar", true, [][3]string{{"140", "89", "95"}}, 2, "evaluation_complete", "unresolved", "순서 불명", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bars, row := diamondContractBars(tc.mirror, tc.post, "90", "100", "104", tc.deadline)
			cutoff := bars[len(bars)-1].End
			out := observePractice(row, bars, cutoff, false)
			if out.Result.Key != tc.resultKey || out.Diamond == nil || out.Diamond.Entry.Key != "filled" {
				t.Fatalf("outcome = %+v", out)
			}
			valid, invalid := out.Diamond.Variants[0], out.Diamond.Variants[1]
			if valid.InvalidRisk || valid.Exit.Key != tc.validKey {
				t.Fatalf("valid variant = %+v", valid)
			}
			if !invalid.InvalidRisk || invalid.Exit.Key != "" || invalid.Adverse != "" || invalid.Retest != "" || invalid.Bars != 0 ||
				!strings.Contains(invalid.Full, "평가 불가") || !strings.Contains(invalid.Half, "평가 불가") {
				t.Fatalf("invalid variant was evaluated = %+v", invalid)
			}
			nowFunc = func() time.Time { return cutoff }
			t.Cleanup(func() { nowFunc = time.Now })
			status, exit := rrPracticeOutcome(server{chart: diamondContractSource(bars)},
				httptest.NewRequest(http.MethodGet, "/", nil), row)
			if status != tc.record || exit != tc.exit {
				t.Fatalf("record = status %q exit %q, want %q %q", status, exit, tc.record, tc.exit)
			}
		})
	}
}

// The apex stop of a one-sided breakout is always on the loss side, so no row
// has both stops invalid. Here the right-hand lines have crossed and both closes
// are past both of them: there is no entry and no risk to judge.
func TestPracticeDiamondBothInvalidRisk(t *testing.T) {
	bars, row := diamondContractBars(false, [][3]string{{"200", "1", "95"}}, "100", "105", "106", 2)
	cutoff := bars[len(bars)-1].End
	out := observePractice(row, bars, cutoff, false)
	if out.Result.Key != "break_unfilled" || !out.Result.At.Equal(bars[6].At) ||
		out.Diamond == nil || out.Diamond.Entry.Key != "" || out.Diamond.EntryPrice != "" || out.Diamond.Target != "" {
		t.Fatalf("crossed lines outcome = %+v", out)
	}
	for _, variant := range out.Diamond.Variants {
		if variant.Exit.Key != "" || variant.Adverse != "" || variant.Retest != "" || variant.Bars != 0 {
			t.Fatalf("variant without an entry was evaluated = %+v", variant)
		}
	}
	nowFunc = func() time.Time { return cutoff }
	t.Cleanup(func() { nowFunc = time.Now })
	s := server{chart: diamondContractSource(bars)}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	status, exit := rrPracticeOutcome(s, req, row)
	if status != "진행 중" || exit != "" {
		t.Fatalf("record = status %q exit %q, want 진행 중 with no exit", status, exit)
	}
	page := rrRecordPage{Preference: predictions.RRRecordPreference{RiskPercent: "1"}}
	page.addPractice(s, req, row)
	if len(page.Records) != 1 || page.Records[0].Outcome != "진행 중" ||
		page.Records[0].Realised != "" || page.Records[0].exactRealised != nil {
		t.Fatalf("record item = %+v", page.Records)
	}
	page.summarize()
	if len(page.BySetup) != 0 || len(page.ByMarket) != 0 || len(page.ByTF) != 0 {
		t.Fatalf("unfilled row counted in summary = %+v", page.Summaries)
	}
	body := diamondContractPage(t, bars, row, 6)
	requireText(t, html.UnescapeString(body), `data-outcome="break_unfilled"`, "돌파 미체결",
		practiceTime(bars[6].At))
	rejectText(t, body, "돌파 종가 진입", "진입 후", "최대 역행폭", "경계 복귀", "관찰 기한 종료")

	// A close past the upper line alone enters; both stops are below it.
	bars, row = diamondContractBars(false, [][3]string{{"200", "1", "150"}}, "100", "105", "106", 2)
	out = observePractice(row, bars, cutoff, false)
	if out.Result.Key != "deadline_exit" || out.Diamond == nil || out.Diamond.EntryPrice != "150" ||
		out.Diamond.Entry.At != practiceTime(bars[6].End) {
		t.Fatalf("one-sided close outcome = %+v diamond = %+v", out.Result, out.Diamond)
	}
	for _, variant := range out.Diamond.Variants {
		if variant.InvalidRisk || variant.Exit.Key != "deadline_exit" {
			t.Fatalf("variant = %+v", variant)
		}
	}
}

func TestPracticeDiamondInvalidRiskVariantPageHidesStatistics(t *testing.T) {
	bars, row := diamondContractBars(false, [][3]string{{"101", "99", "100"}, {"140", "101", "138"}}, "90", "100", "104", 3)
	body := diamondContractPage(t, bars, row, 7)
	text := html.UnescapeString(body)
	requireText(t, text, `data-outcome="evaluation_complete"`, "평가 완료", "반대 꼭짓점 손절 90", "목표 먼저 도달",
		"최근 스윙 손절 100", "평가 불가 (손절이 손실 방향에 없음)", "진입 후 2봉")
	if strings.Count(text, "진입 후") != 1 || strings.Count(text, "최대 역행폭") != 1 || strings.Count(text, "경계 복귀") != 1 {
		t.Fatalf("invalid variant showed statistics: %s", text)
	}
}

// diamondSampleRow is the row the save form stores for the fixture sample,
// saved at the given bar.
func diamondSampleRow(bars []chartBar, mirror bool, cursor, deadline int) predictions.PracticeRow {
	point := func(i int, price int) predictions.PracticeDiamondPoint {
		if mirror {
			price = 220 - price
		}
		return predictions.PracticeDiamondPoint{At: bars[i].At, Price: strconv.Itoa(price)}
	}
	row := predictions.PracticeRow{
		Market: "upbit", Symbol: "KRW-BTC", TF: "1h", Kind: predictions.PracticeDiamond,
		Direction: "bull", RRSide: "long", RREntry: "101", RRStop: "90", RRTarget: "120",
		Deadline: deadline, CursorAt: bars[cursor].At,
		Diamond: &predictions.PracticeDiamondAnchors{
			Start: point(14, 110), High: point(15, 130), Low: point(16, 90),
			LowerHigh: point(17, 124), HigherLow: point(18, 100),
		},
	}
	if mirror {
		row.Direction, row.RRSide, row.RREntry, row.RRStop, row.RRTarget = "bear", "short", "99", "110", "80"
		row.Diamond.High, row.Diamond.Low = row.Diamond.Low, row.Diamond.High
		row.Diamond.LowerHigh, row.Diamond.HigherLow = row.Diamond.HigherLow, row.Diamond.LowerHigh
	}
	return row
}

// diamondSampleBars returns the fixture sample as evaluation bars, extended
// with {open, high, low, close} candles written for the long side.
func diamondSampleBars(t *testing.T, mirror bool, more ...[4]int) []chartBar {
	t.Helper()
	_, _, source := diamondPracticeFixture(t, mirror, false)
	for _, c := range more {
		if mirror {
			c = [4]int{220 - c[0], 220 - c[2], 220 - c[1], 220 - c[3]}
		}
		at := time.Unix(practiceSlot(len(source)), 0)
		source = append(source, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: "upbit", Open: strconv.Itoa(c[0]), High: strconv.Itoa(c[1]),
				Low: strconv.Itoa(c[2]), Close: strconv.Itoa(c[3])},
			End: at.Add(time.Hour), Complete: true,
		})
	}
	bars := make([]chartBar, len(source))
	for i, bar := range source {
		bars[i] = chartBar{At: bar.At, End: bar.End, Known: true, Follows: i > 0,
			OpenS: bar.Open, HighS: bar.High, LowS: bar.Low, CloseS: bar.Close}
	}
	return bars
}

// windowedPracticeSource reads only the requested range, as the store does.
type windowedPracticeSource struct{ practiceChartSource }

func (s windowedPracticeSource) ReadChart(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
	var out []chartseries.Bar
	for _, bar := range s.practiceChartSource {
		if !bar.At.Before(q.From) && bar.At.Before(q.Until) {
			out = append(out, bar)
		}
	}
	return chartseries.Result{Bars: out}, nil
}

func TestPracticeDiamondStartsAtSavedCursor(t *testing.T) {
	for _, mirror := range []bool{false, true} {
		t.Run(fmt.Sprintf("mirror=%t", mirror), func(t *testing.T) {
			// Bars 20 and 21 closed past the boundary before the save at 22.
			bars := diamondSampleBars(t, mirror, [4]int{158, 162, 150, 155}, [4]int{155, 165, 150, 160})
			row := diamondSampleRow(bars, mirror, 22, 2)

			// The deadline is bars 23 and 24, so it is still open after 23.
			for _, last := range []int{22, 23} {
				out := observePractice(row, bars[:last+1], bars[last].End, false)
				if out.Result.Key != "pending" || out.Diamond != nil {
					t.Fatalf("at bar %d: outcome = %+v diamond = %+v", last, out.Result, out.Diamond)
				}
			}
			out := observePractice(row, bars, bars[24].End, false)
			// The first bar that can be the entry is bar 23, at its own close.
			price := map[bool]string{false: "155", true: "65"}[mirror]
			if out.Diamond == nil || out.Diamond.EntryPrice != price || out.Diamond.Entry.At != practiceTime(bars[23].End) {
				t.Fatalf("a seen bar became the entry = %+v, want bar 23 at %s", out.Diamond, price)
			}
			if out.Result.Key != "deadline_exit" || !out.Result.At.Equal(bars[24].At) {
				t.Fatalf("result = %+v, want deadline_exit at bar 24", out.Result)
			}
		})
	}
}

// A save long after the last anchor needs a history read that starts at the
// saved cursor.
func TestPracticeDiamondHistoryStartsAtSavedCursor(t *testing.T) {
	var more [][4]int
	for i := 23; i <= 200; i++ {
		more = append(more, [4]int{106, 110, 102, 106})
	}
	bars := diamondSampleBars(t, false, more...)
	row := diamondSampleRow(bars, false, 180, 2)
	nowFunc = func() time.Time { return bars[len(bars)-1].End }
	s := server{chart: windowedPracticeSource{diamondContractSource(bars)}}
	history := s.practiceHistory(context.Background(), row, nowFunc())
	out := observePractice(row, history, nowFunc(), false)
	if out.Result.Key != "break_unfilled" || !out.Result.At.Equal(bars[182].At) {
		t.Fatalf("result = %+v, history = %d bars", out.Result, len(history))
	}
}

// setDiamondBar writes a long-side {open, high, low, close} candle.
func setDiamondBar(bars []chartBar, mirror bool, i int, c [4]int) {
	if mirror {
		c = [4]int{220 - c[0], 220 - c[2], 220 - c[1], 220 - c[3]}
	}
	bars[i].OpenS, bars[i].HighS = strconv.Itoa(c[0]), strconv.Itoa(c[1])
	bars[i].LowS, bars[i].CloseS = strconv.Itoa(c[2]), strconv.Itoa(c[3])
}

func TestPracticeDiamondSeenBreakoutIsNotAnEntry(t *testing.T) {
	for _, mirror := range []bool{false, true} {
		t.Run(fmt.Sprintf("mirror=%t", mirror), func(t *testing.T) {
			bars := diamondSampleBars(t, mirror)
			// Bar 19 now closes past the boundary of 118 before the save.
			setDiamondBar(bars, mirror, 19, [4]int{115, 123, 105, 119})
			out := observePractice(diamondSampleRow(bars, mirror, 19, 1), bars, bars[20].End, false)
			price := map[bool]string{false: "120", true: "100"}[mirror]
			if out.Diamond == nil || out.Diamond.EntryPrice != price || out.Diamond.Entry.At != practiceTime(bars[20].End) {
				t.Fatalf("entry = %+v, want the close of bar 20 at %s", out.Diamond, price)
			}
		})
	}
}

// At bar 21 of the sample the right-hand lines have crossed: the upper one is at
// 112 and the lower one at 115 (105 and 108 when mirrored). Only a close past
// one of them alone enters, on that side.
func TestPracticeDiamondEntryAfterLinesMeet(t *testing.T) {
	for _, mirror := range []bool{false, true} {
		for _, tc := range []struct {
			name             string
			close21, close22 int    // written for the long side
			side             string // the direction that enters, unmirrored
			entry            int
		}{
			{"above only", 120, 113, "bull", 21},
			{"below only", 100, 113, "bear", 21},
			{"both then above", 113, 125, "bull", 22},
			{"both then below", 113, 105, "bear", 22},
		} {
			for _, direction := range []string{"bull", "bear"} {
				t.Run(fmt.Sprintf("mirror=%t/%s/%s", mirror, tc.name, direction), func(t *testing.T) {
					bars := diamondSampleBars(t, mirror)
					setDiamondBar(bars, mirror, 20, [4]int{118, 127, 92, 112}) // between the lines
					setDiamondBar(bars, mirror, 21, [4]int{117, 126, 99, tc.close21})
					setDiamondBar(bars, mirror, 22, [4]int{113, 126, 99, tc.close22})
					row := diamondSampleRow(bars, mirror, 19, 3)
					row.Direction = direction
					out := observePractice(row, bars, bars[22].End, false)
					if out.Diamond == nil {
						t.Fatalf("outcome = %+v", out)
					}
					if (direction == tc.side) == mirror {
						if out.Result.Key != "break_unfilled" || !out.Result.At.Equal(bars[22].At) || out.Diamond.Entry.Key != "" {
							t.Fatalf("outcome = %+v diamond = %+v, want no entry", out.Result, out.Diamond)
						}
						return
					}
					price := tc.close21
					if tc.entry == 22 {
						price = tc.close22
					}
					if mirror {
						price = 220 - price
					}
					if out.Diamond.EntryPrice != strconv.Itoa(price) || out.Diamond.Entry.At != practiceTime(bars[tc.entry].End) {
						t.Fatalf("diamond = %+v, want entry at bar %d for %d", out.Diamond, tc.entry, price)
					}
				})
			}
		}
	}
}

func TestPracticeDiamondBothSidesUntilDeadlineIsNoBreakout(t *testing.T) {
	for _, mirror := range []bool{false, true} {
		for _, direction := range []string{"bull", "bear"} {
			t.Run(fmt.Sprintf("mirror=%t/%s", mirror, direction), func(t *testing.T) {
				bars := diamondSampleBars(t, mirror)
				setDiamondBar(bars, mirror, 20, [4]int{118, 127, 92, 112})
				setDiamondBar(bars, mirror, 21, [4]int{113, 121, 108, 113})
				setDiamondBar(bars, mirror, 22, [4]int{113, 121, 108, 113})
				// The one bar of this row closes between the lines.
				quietRow := diamondSampleRow(bars, mirror, 19, 1)
				quietRow.Direction = direction
				quiet := observePractice(quietRow, bars, bars[20].End, false)
				// Both bars of this row close past both crossed lines.
				row := diamondSampleRow(bars, mirror, 20, 2)
				row.Direction = direction
				open := observePractice(row, bars[:22], bars[21].End, true)
				if open.Result.Key != "pending" || !open.Provisional {
					t.Fatalf("open window = %+v", open)
				}
				out := observePractice(row, bars, bars[22].End, false)
				if quiet.Result.Key != "break_unfilled" || out.Result.Key != quiet.Result.Key ||
					!out.Result.At.Equal(bars[22].At) || out.Diamond == nil || out.Diamond.Entry.Key != "" ||
					out.Diamond.Variants[0].Exit.Key != "" || out.Diamond.Variants[1].Exit.Key != "" {
					t.Fatalf("outcome = %+v diamond = %+v, no breakout = %+v", out.Result, out.Diamond, quiet.Result)
				}
			})
		}
	}
}

// The chart detector and the practice take the same breakout over the same bars
// and right-hand lines, after the lines have met.
func TestPracticeDiamondEntryMatchesDetectorAfterLinesMeet(t *testing.T) {
	for _, tc := range []struct{ direction, breakout string }{{"bull", "110"}, {"bear", "100"}} {
		t.Run(tc.direction, func(t *testing.T) {
			var source []chartseries.Bar
			add := func(high, low, closePrice string) {
				at := practiceBase.Add(time.Duration(len(source)) * time.Hour)
				source = append(source, chartseries.Bar{
					Row: chartseries.Row{At: at, Venue: "upbit", Open: closePrice, High: high, Low: low, Close: closePrice},
					End: at.Add(time.Hour), Complete: true,
				})
			}
			// The swings of a diamond top after an uptrend, one {slot, price} each.
			turns := [][2]int{{0, 84}, {2, 90}, {6, 80}, {10, 100}, {14, 85},
				{18, 110}, {22, 100}, {26, 120}, {30, 90}, {34, 116}, {38, 96}}
			for i := 1; i < len(turns); i++ {
				a, b := turns[i-1], turns[i]
				for slot := a[0]; slot < b[0]; slot++ {
					price := a[1] + (b[1]-a[1])*(slot-a[0])/(b[0]-a[0])
					high, low, closePrice := price+1, price-1, price
					switch {
					case slot == a[0] && i%2 == 0:
						high, low, closePrice = price, price-2, price-1
					case slot == a[0] && i > 1:
						high, low, closePrice = price+2, price, price+1
					}
					add(strconv.Itoa(high), strconv.Itoa(low), strconv.Itoa(closePrice))
				}
			}
			add("98", "96", "97")
			add("102", "99", "100")
			add("107", "104", "106")
			for len(source) < 52 {
				add("107", "105.75", "106") // between the lines
			}
			add("107", "106.5", "106.75")
			add("108", "106", "107") // past both crossed lines
			add("108", "106", "107")
			add("111", "99", tc.breakout) // slot 55, past one line only
			add("111", "99", "107")

			last := source[len(source)-1].End
			q := chartseries.Request{Market: "upbit", TF: "1h", From: source[0].At, Until: last, AsOf: last}
			var found []chartseries.Pattern
			for _, p := range chartseries.DetectPatterns(q.AsOf, source, chartseries.Detect(q, source).Pivots) {
				if p.Diamond != nil {
					found = append(found, p)
				}
			}
			if len(found) != 1 {
				t.Fatalf("diamonds = %+v", found)
			}
			p := found[0]
			lines := p.Diamond
			if !p.BreakAt.Equal(source[55].At) || p.BreakUp != (tc.direction == "bull") ||
				lines.UpperRight.PriceAt(p.BreakAt).Cmp(lines.LowerRight.PriceAt(p.BreakAt)) >= 0 {
				t.Fatalf("detector breakout = %+v, want slot 55 after the lines meet", p)
			}

			point := func(p chartseries.DiamondPoint) predictions.PracticeDiamondPoint {
				return predictions.PracticeDiamondPoint{At: p.At, Price: exactDecimal(p.Price)}
			}
			bars := make([]chartBar, len(source))
			for i, bar := range source {
				bars[i] = chartBar{At: bar.At, End: bar.End, Known: true, Follows: i > 0,
					OpenS: bar.Open, HighS: bar.High, LowS: bar.Low, CloseS: bar.Close}
			}
			row := predictions.PracticeRow{
				Market: "upbit", Symbol: "KRW-BTC", TF: "1h", Kind: predictions.PracticeDiamond,
				Direction: tc.direction, Deadline: len(bars) - 42, CursorAt: bars[41].At,
				Diamond: &predictions.PracticeDiamondAnchors{
					Start: point(lines.UpperLeft[0]), High: point(lines.UpperRight[0]), Low: point(lines.LowerRight[0]),
					LowerHigh: point(lines.UpperRight[1]), HigherLow: point(lines.LowerRight[1]),
				},
			}
			out := observePractice(row, bars, last, false)
			if out.Diamond == nil || out.Diamond.Entry.At != practiceTime(p.ConfirmedAt) ||
				out.Diamond.EntryPrice != exactDecimal(p.DiamondEntry) {
				t.Fatalf("practice = %+v diamond = %+v, detector entry %s at %s",
					out.Result, out.Diamond, exactDecimal(p.DiamondEntry), practiceTime(p.ConfirmedAt))
			}
		})
	}
}

func TestPracticeDiamondOpenVariantExitsAtDeadline(t *testing.T) {
	// The entry is the close of bar 20. The swing stop is 100 and the apex
	// stop 90; the target of 160 is not reached.
	cases := []struct {
		name          string
		low, deadline int
		apex, swing   string
		record        string
	}{
		{"both open", 105, 2, "deadline_exit", "deadline_exit", "진행 중"},
		{"entry in the last bar", 105, 1, "deadline_exit", "deadline_exit", "진행 중"},
		{"stop and deadline", 99, 2, "deadline_exit", "stopped", "손절"},
	}
	for _, mirror := range []bool{false, true} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("mirror=%t/%s", mirror, tc.name), func(t *testing.T) {
				bars := diamondSampleBars(t, mirror)
				setDiamondBar(bars, mirror, 21, [4]int{117, 124, tc.low, 114})
				lastAt := 19 + tc.deadline
				bars = bars[:lastAt+1]
				row := diamondSampleRow(bars, mirror, 19, tc.deadline)
				cutoff := bars[lastAt].End
				out := observePractice(row, bars, cutoff, false)
				if out.Result.Key != "deadline_exit" || out.Diamond == nil {
					t.Fatalf("outcome = %+v", out)
				}
				last := practiceTime(bars[lastAt].At)
				for j, key := range []string{tc.apex, tc.swing} {
					exit := out.Diamond.Variants[j].Exit
					if exit.Key != key || key == "deadline_exit" && exit.At != last {
						t.Fatalf("variant %d exit = %+v, want %q", j, exit, key)
					}
				}
				nowFunc = func() time.Time { return cutoff }
				t.Cleanup(func() { nowFunc = time.Now })
				status, _ := rrPracticeOutcome(server{chart: diamondContractSource(bars)},
					httptest.NewRequest(http.MethodGet, "/", nil), row)
				if status != tc.record {
					t.Fatalf("record = %q, want %q", status, tc.record)
				}
				if tc.apex == tc.swing {
					body := diamondContractPage(t, bars, row, lastAt)
					requireText(t, body, "관찰 기한 종료 · "+last)
					rejectText(t, body, "청산 미확인")
				}
			})
		}
	}
}

// Two stops on one entry share the target, so no bars give a target beside a
// variant that is still open. The record rule is checked on the exits.
func TestRRRecordDiamondDeadlineExitDecidesNothing(t *testing.T) {
	row := predictions.PracticeRow{RRStop: "90", RRTarget: "120"}
	for _, tc := range []struct{ first, second, status, exit string }{
		{"target_first", "deadline_exit", "목표", "120"},
		{"deadline_exit", "target_first", "목표", "120"},
		{"stopped", "deadline_exit", "손절", "90"},
		{"deadline_exit", "deadline_exit", "진행 중", ""},
	} {
		status, exit := rrDiamondOutcome(row, [2]practiceDiamondVariant{
			{Exit: practiceEventView{Key: tc.first}}, {Exit: practiceEventView{Key: tc.second}},
		})
		if status != tc.status || exit != tc.exit {
			t.Fatalf("%s + %s = %q %q, want %q %q", tc.first, tc.second, status, exit, tc.status, tc.exit)
		}
	}
}

func TestPracticeDiamondTargetBarRetest(t *testing.T) {
	// The entry is the close of bar 20. In bar 21 the boundary is 112 and the
	// target 160.
	for _, mirror := range []bool{false, true} {
		for _, tc := range []struct {
			name   string
			open   int
			retest string
		}{
			{"opens inside", 111, "예"},
			{"opens outside and touches", 114, "순서 불명"},
		} {
			t.Run(fmt.Sprintf("mirror=%t/%s", mirror, tc.name), func(t *testing.T) {
				bars := diamondSampleBars(t, mirror)
				setDiamondBar(bars, mirror, 21, [4]int{tc.open, 165, 105, 150})
				out := observePractice(diamondSampleRow(bars, mirror, 19, 3), bars, bars[22].End, false)
				if out.Diamond == nil {
					t.Fatalf("outcome = %+v", out)
				}
				for _, v := range out.Diamond.Variants {
					if v.Exit.Key != "target_first" || v.Retest != tc.retest {
						t.Fatalf("variant = %+v, want retest %q", v, tc.retest)
					}
				}
			})
		}
	}
}

// The list must not show a row before the bar holding its saved cursor closes.
func TestPracticeDiamondRecordHiddenUntilSavedCursorCloses(t *testing.T) {
	bars := diamondSampleBars(t, false)
	row := diamondSampleRow(bars, false, 19, 3)
	row.CursorAt = bars[19].At.Add(30 * time.Minute)
	saved := practiceTime(row.CursorAt)
	if body := diamondContractPage(t, bars, row, 19); strings.Contains(body, saved) {
		t.Fatal("record listed while its saved cursor bar was open")
	}
	requireText(t, diamondContractPage(t, bars, row, 20), saved)
}
