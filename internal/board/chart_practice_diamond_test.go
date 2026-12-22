package board

import (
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
	form := url.Values{"kind": {"diamond"}, "direction": {direction}, "deadline": {"4"}}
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
		Deadline: 2, CursorAt: bars[19].At,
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
			LowerHigh: predictions.PracticeDiamondPoint{At: bars[4].At, Price: flip(higherLow)},
			HigherLow: predictions.PracticeDiamondPoint{At: bars[3].At, Price: flip(lowerHigh)},
		}
		direction, side, rrEntry, rrStop, rrTarget = "bear", "short", "122", "130", "82"
	} else {
		anchors = &predictions.PracticeDiamondAnchors{
			Start:     predictions.PracticeDiamondPoint{At: bars[0].At, Price: "110"},
			High:      predictions.PracticeDiamondPoint{At: bars[1].At, Price: apexHigh},
			Low:       predictions.PracticeDiamondPoint{At: bars[2].At, Price: low},
			LowerHigh: predictions.PracticeDiamondPoint{At: bars[3].At, Price: lowerHigh},
			HigherLow: predictions.PracticeDiamondPoint{At: bars[4].At, Price: higherLow},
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
		{"top neither reached", false, [][3]string{{"101", "99", "100"}, {"120", "99", "110"}}, 3, "deadline_exit", "", "진행 중", ""},
		{"bottom target reached", true, [][3]string{{"101", "99", "100"}, {"140", "101", "138"}}, 3, "evaluation_complete", "target_first", "목표", "82"},
		{"bottom neither reached", true, [][3]string{{"101", "99", "100"}, {"120", "99", "110"}}, 3, "deadline_exit", "", "진행 중", ""},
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

func TestPracticeDiamondBothInvalidRisk(t *testing.T) {
	bars, row := diamondContractBars(false, [][3]string{{"200", "1", "150"}}, "100", "105", "106", 2)
	cutoff := bars[len(bars)-1].End
	out := observePractice(row, bars, cutoff, false)
	if out.Result.Key != "invalid_risk" || !out.Result.At.Equal(bars[5].At) ||
		out.Diamond == nil || out.Diamond.Entry.Key != "filled" || out.Diamond.EntryPrice != "98" || out.Diamond.Target != "138" {
		t.Fatalf("both invalid outcome = %+v", out)
	}
	for _, variant := range out.Diamond.Variants {
		if !variant.InvalidRisk || variant.Exit.Key != "" || variant.Adverse != "" || variant.Retest != "" || variant.Bars != 0 ||
			!strings.Contains(variant.Full, "평가 불가 (손절이 손실 방향에 없음)") ||
			!strings.Contains(variant.Half, "평가 불가 (손절이 손실 방향에 없음)") {
			t.Fatalf("invalid variant was evaluated = %+v", variant)
		}
	}
	nowFunc = func() time.Time { return cutoff }
	t.Cleanup(func() { nowFunc = time.Now })
	s := server{chart: diamondContractSource(bars)}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	status, exit := rrPracticeOutcome(s, req, row)
	if status != "평가 불가" || exit != "" {
		t.Fatalf("record = status %q exit %q, want 평가 불가 with no exit", status, exit)
	}
	page := rrRecordPage{Preference: predictions.RRRecordPreference{RiskPercent: "1"}}
	page.addPractice(s, req, row)
	if len(page.Records) != 1 || page.Records[0].Outcome != "평가 불가" ||
		page.Records[0].Realised != "" || page.Records[0].exactRealised != nil {
		t.Fatalf("record item = %+v", page.Records)
	}
	page.summarize()
	if len(page.BySetup) != 0 || len(page.ByMarket) != 0 || len(page.ByTF) != 0 {
		t.Fatalf("invalid risk counted in summary = %+v", page.Summaries)
	}
	body := diamondContractPage(t, bars, row, 6)
	requireText(t, html.UnescapeString(body), `data-outcome="invalid_risk"`, "평가 불가 (손절이 손실 방향에 없음)",
		practiceTime(bars[5].At), "반대 꼭짓점 손절 100", "최근 스윙 손절 105")
	rejectText(t, body, "진입 후", "최대 역행폭", "경계 복귀")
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
