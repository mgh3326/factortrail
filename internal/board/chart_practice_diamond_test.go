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
