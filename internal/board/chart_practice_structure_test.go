package board

import (
	"context"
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

func structurePivot(kind, price string, at, confirmed time.Time) chartseries.Pivot {
	return chartseries.Pivot{Kind: kind, Price: price, Venue: "upbit", At: at, ConfirmedAt: confirmed}
}

func TestStructureExpectedGradingTable(t *testing.T) {
	at := func(slot int) time.Time { return practiceBase.Add(time.Duration(slot) * time.Hour) }
	confirmed := func(slot int) time.Time { return practiceBase.Add(time.Duration(slot+2) * time.Hour) }
	asOf := practiceBase.Add(100 * time.Hour)
	up := []chartseries.Pivot{
		structurePivot("high", "10", at(0), confirmed(0)),
		structurePivot("low", "8", at(1), confirmed(1)),
		structurePivot("high", "11", at(4), confirmed(4)),
		structurePivot("low", "9", at(5), confirmed(5)),
	}
	review := append(append([]chartseries.Pivot(nil), up...), structurePivot("low", "8.5", at(6), confirmed(6)))
	opposite := append(append([]chartseries.Pivot(nil), review...), structurePivot("high", "10.5", at(7), confirmed(7)))
	down := []chartseries.Pivot{
		structurePivot("high", "12", at(0), confirmed(0)),
		structurePivot("low", "9", at(1), confirmed(1)),
		structurePivot("high", "11", at(4), confirmed(4)),
		structurePivot("low", "8", at(5), confirmed(5)),
	}
	downReview := append(append([]chartseries.Pivot(nil), down...), structurePivot("high", "11.5", at(6), confirmed(6)))
	downOpposite := append(append([]chartseries.Pivot(nil), downReview...), structurePivot("low", "8.5", at(7), confirmed(7)))
	lowerHighBeforeBreak := append(append([]chartseries.Pivot(nil), up...), structurePivot("high", "10.5", at(6), confirmed(6)))
	brokenAfterLowerHigh := append(append([]chartseries.Pivot(nil), lowerHighBeforeBreak...), structurePivot("low", "8.5", at(7), confirmed(7)))
	oppositeAfterBreak := append(append([]chartseries.Pivot(nil), brokenAfterLowerHigh...), structurePivot("high", "10.2", at(8), confirmed(8)))
	upBroken := append(append([]chartseries.Pivot(nil), up...),
		structurePivot("high", "12", at(8), confirmed(8)),
		structurePivot("low", "8.5", at(9), confirmed(9)))
	upRecovered := append(append([]chartseries.Pivot(nil), upBroken...),
		structurePivot("high", "13", at(12), confirmed(12)),
		structurePivot("low", "10", at(13), confirmed(13)))
	downBroken := append(append([]chartseries.Pivot(nil), down...), structurePivot("high", "11.5", at(8), confirmed(8)))
	downRecovered := append(append([]chartseries.Pivot(nil), downBroken...),
		structurePivot("high", "10.5", at(12), confirmed(12)),
		structurePivot("low", "7.5", at(13), confirmed(13)))
	upOutside := append(append([]chartseries.Pivot(nil), up...),
		structurePivot("high", "11.5", at(8), confirmed(8)),
		structurePivot("low", "8.5", at(8), confirmed(8)))
	upFlipped := append(append([]chartseries.Pivot(nil), oppositeAfterBreak...), structurePivot("low", "8", at(9), confirmed(9)))
	downFlipped := append(append([]chartseries.Pivot(nil), downOpposite...), structurePivot("high", "12", at(8), confirmed(8)))
	downOutside := append(append([]chartseries.Pivot(nil), down...),
		structurePivot("high", "12.5", at(8), confirmed(8)),
		structurePivot("low", "8.5", at(8), confirmed(8)))
	cases := []struct {
		name     string
		pivots   []chartseries.Pivot
		asOf     time.Time
		expected string
	}{
		{"no swings", nil, asOf, structureStateUndecided},
		{"one high and low", up[:2], asOf, structureStateUndecided},
		{"up kept", up, asOf, structureStateKept},
		{"up break of last higher low", review, asOf, structureStateReview},
		{"up confirmed lower high after break", opposite, asOf, structureStateOpposite},
		{"down kept", down, asOf, structureStateKept},
		{"down break of last lower high", downReview, asOf, structureStateReview},
		{"down confirmed higher low after break", downOpposite, asOf, structureStateOpposite},
		{"lower high before break is undecided", lowerHighBeforeBreak, asOf, structureStateUndecided},
		{"break after lower high is review", brokenAfterLowerHigh, asOf, structureStateReview},
		{"lower high after break is opposite", oppositeAfterBreak, asOf, structureStateOpposite},
		{"up opposite then lower low is a downward trend", upFlipped, asOf, structureStateKept},
		{"down opposite then higher high is an upward trend", downFlipped, asOf, structureStateKept},
		{"up break is review until fresh pair", upBroken, asOf, structureStateReview},
		{"up break recovers on fresh HH+HL", upRecovered, asOf, structureStateKept},
		{"down break is review until fresh pair", downBroken, asOf, structureStateReview},
		{"down break recovers on fresh LH+LL", downRecovered, asOf, structureStateKept},
		{"up outside candle break is review", upOutside, asOf, structureStateReview},
		{"down outside candle break is review", downOutside, asOf, structureStateReview},
		{"confirmed after the step is ignored", opposite, practiceBase.Add(7 * time.Hour), structureStateKept},
		{"before the last kept confirmation is undecided", opposite, practiceBase.Add(6 * time.Hour), structureStateUndecided},
		{"confirmed up to the step only", opposite, confirmed(5), structureStateKept},
		{"unconfirmed provisional is ignored", []chartseries.Pivot{
			{Kind: "high", Price: "10", At: at(0)},
			{Kind: "low", Price: "8", At: at(1)},
			{Kind: "high", Price: "11", At: at(4)},
			{Kind: "low", Price: "9", At: at(5)},
		}, asOf, structureStateUndecided},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := structureExpected(tc.pivots, tc.asOf); got != tc.expected {
				t.Fatalf("structureExpected = %s, want %s", got, tc.expected)
			}
		})
	}
}

// TestStructureExpectedRecoveryNeedsNewHighAndNewLow: a broken trend is
// recovered only by a high and a low that are both after the break.
func TestStructureExpectedRecoveryNeedsNewHighAndNewLow(t *testing.T) {
	at := func(slot int) time.Time { return practiceBase.Add(time.Duration(slot) * time.Hour) }
	swing := func(kind, price string, slot int) chartseries.Pivot {
		return structurePivot(kind, price, at(slot), at(slot+2))
	}
	with := func(base []chartseries.Pivot, more ...chartseries.Pivot) []chartseries.Pivot {
		return append(append([]chartseries.Pivot(nil), base...), more...)
	}
	// H10, L8, H11, L9, H12 is an upward trend. L8.5 breaks the higher low 9.
	up := []chartseries.Pivot{
		swing("high", "10", 0), swing("low", "8", 1), swing("high", "11", 2),
		swing("low", "9", 3), swing("high", "12", 4),
	}
	upBroken := with(up, swing("low", "8.5", 5))
	upOldHigh := with(upBroken, swing("low", "8.75", 6))
	// The mirror: L10, H12, L9, H11, L8 is a downward trend. H11.5 breaks the
	// lower high 11.
	down := []chartseries.Pivot{
		swing("low", "10", 0), swing("high", "12", 1), swing("low", "9", 2),
		swing("high", "11", 3), swing("low", "8", 4),
	}
	downBroken := with(down, swing("high", "11.5", 5))
	downOldLow := with(downBroken, swing("high", "11.25", 6))
	cases := []struct {
		name     string
		pivots   []chartseries.Pivot
		expected string
	}{
		{"up higher low after break with a high before it", upOldHigh, structureStateReview},
		{"up then a new high", with(upOldHigh, swing("high", "12.5", 7)), structureStateKept},
		{"up only a new high after break", with(upBroken, swing("high", "12.5", 6)), structureStateReview},
		{"up only a new low after break", upOldHigh, structureStateReview},
		{"up high at the time of the break", with(up, swing("high", "12.5", 5), swing("low", "8.5", 5), swing("low", "8.75", 6)), structureStateReview},
		// A second venue reports a higher low at the time of the break.
		{"up higher low at the time of the break", with(upBroken, swing("low", "9.5", 5), swing("high", "12.5", 6)), structureStateReview},
		{"down lower high after break with a low before it", downOldLow, structureStateReview},
		{"down then a new low", with(downOldLow, swing("low", "7.5", 7)), structureStateKept},
		{"down only a new low after break", with(downBroken, swing("low", "7.5", 6)), structureStateReview},
		{"down only a new high after break", downOldLow, structureStateReview},
		{"down low at the time of the break", with(down, swing("high", "11.5", 5), swing("low", "7.5", 5), swing("high", "11.25", 6)), structureStateReview},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := structureExpected(tc.pivots, at(100)); got != tc.expected {
				t.Fatalf("structureExpected = %s, want %s", got, tc.expected)
			}
		})
	}
}

// TestStructureExpectedIgnoresLaterConfirmations proves the expected state at
// a bar never changes when a swing confirms after that bar.
func TestStructureExpectedIgnoresLaterConfirmations(t *testing.T) {
	at := func(slot int) time.Time { return practiceBase.Add(time.Duration(slot) * time.Hour) }
	confirmed := func(slot int) time.Time { return practiceBase.Add(time.Duration(slot+2) * time.Hour) }
	pivots := []chartseries.Pivot{
		structurePivot("high", "10", at(0), confirmed(0)),
		structurePivot("low", "8", at(1), confirmed(1)),
		structurePivot("high", "11", at(4), confirmed(4)),
		structurePivot("low", "9", at(5), confirmed(5)),
		structurePivot("low", "8.5", at(6), confirmed(20)),
		structurePivot("high", "10.5", at(7), confirmed(21)),
	}
	if got := structureExpected(pivots, confirmed(5)); got != structureStateKept {
		t.Fatalf("before later confirmations: %s, want kept", got)
	}
	if got := structureExpected(pivots, confirmed(21)); got != structureStateOpposite {
		t.Fatalf("after later confirmations: %s, want opposite", got)
	}
}

type structureMemory struct {
	practiceMemory
	structureRows []predictions.StructurePracticeRow
}

func (m *structureMemory) InsertStructurePractice(_ context.Context, row predictions.StructurePracticeRow) error {
	row.ID, row.SavedAt = int64(len(m.structureRows)+1), nowFunc()
	m.structureRows = append(m.structureRows, row)
	return nil
}

func (m *structureMemory) ListStructurePractice(_ context.Context, owner, market, symbol, tf string, sessionStart time.Time) ([]predictions.StructurePracticeRow, error) {
	var out []predictions.StructurePracticeRow
	for _, row := range m.structureRows {
		if strings.EqualFold(row.OwnerEmail, owner) && row.Market == market && row.Symbol == symbol &&
			row.TF == tf && row.SessionStart.Equal(sessionStart) {
			out = append(out, row)
		}
	}
	return out, nil
}

func newStructurePracticeHandler(t *testing.T) (http.Handler, *structureMemory) {
	t.Helper()
	highs := []string{"80", "85", "100", "96", "93", "91", "96", "99", "110", "106", "103", "101", "98", "99", "93", "94", "96", "99", "102", "105", "101", "97", "95"}
	lows := []string{"70", "75", "80", "93", "92", "90", "95", "97", "98", "98", "96", "95", "96", "97", "92", "85", "90", "92", "94", "95", "94", "92", "90"}
	var source practiceChartSource
	for i := range highs {
		at := practiceBase.Add(time.Duration(i) * time.Hour)
		source = append(source, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: "upbit", Open: lows[i], High: highs[i], Low: lows[i], Close: highs[i]},
			End: at.Add(time.Hour), Complete: true,
		})
	}
	nowFunc = func() time.Time { return practiceBase.Add(23*time.Hour + 30*time.Minute) }
	t.Cleanup(func() { nowFunc = time.Now })
	mem := &structureMemory{}
	h, err := New(&fixture{}, WithChart(source), WithChartPractice(mem))
	if err != nil {
		t.Fatal(err)
	}
	return h, mem
}

func structurePracticeHandler(t *testing.T) (http.Handler, *structureMemory) {
	t.Helper()
	h, mem := newStructurePracticeHandler(t)
	return withOperator(h, "op@example.com"), mem
}

func structureSlotText(slot int) string {
	return practiceBase.Add(time.Duration(slot) * time.Hour).In(kst).Format(practiceDateTime)
}

func structureSlotUnix(slot int) string {
	return strconv.FormatInt(practiceBase.Add(time.Duration(slot)*time.Hour).Unix(), 10)
}

func postStructure(t *testing.T, h http.Handler, action string, values url.Values, status int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, html.UnescapeString(action), strings.NewReader(values.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://"+r.Host)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != status {
		t.Fatalf("POST %s = %d, want %d: %.3000s", action, rec.Code, status, rec.Body.String())
	}
	return rec
}

func structureFormAction(t *testing.T, body string) string {
	t.Helper()
	match := regexp.MustCompile(`class="chart-pos-form" method="post" action="([^"]+)"`).FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatal("structure state form not found")
	}
	return match[1]
}

func TestStructurePracticeReplaySavesAndGrades(t *testing.T) {
	h, mem := structurePracticeHandler(t)
	// The replay page links to the new mode.
	replay := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", "", 0), false, http.StatusOK)
	entry := practicePageLink(t, replay, "구조 연습")
	if !strings.Contains(entry, "structure=1") {
		t.Fatalf("structure link = %q", entry)
	}
	first := request(t, h, http.MethodGet, entry, false, http.StatusOK)
	requireText(t, first, "data-structure", `name="structure" value="1"`, `name="market" value="upbit"`, `name="tf" value="1h"`)
	// Choose the start cursor at bar 13. At this bar the confirmed swings are
	// HH+HL (kept); a break and lower high only confirm later.
	start := request(t, h, http.MethodGet, entry+"&start="+url.QueryEscape(structureSlotText(13)), false, http.StatusOK)
	if d := chartJSON(t, start); d.LastT != practiceBase.Add(13*time.Hour).Unix() || len(d.Bars) != 14 {
		t.Fatalf("start chart = last %d, bars %d", d.LastT, len(d.Bars))
	}
	requireText(t, start, "이 봉의 상태", "기준 가격 (선택)")
	action := structureFormAction(t, start)
	rec := postStructure(t, h, action, url.Values{"state": {"opposite"}, "reference_price": {"100.5"}}, http.StatusSeeOther)
	if len(mem.structureRows) != 1 {
		t.Fatalf("saved rows = %d", len(mem.structureRows))
	}
	row := mem.structureRows[0]
	if !row.SessionStart.Equal(practiceBase.Add(13*time.Hour)) || !row.BarAt.Equal(practiceBase.Add(13*time.Hour)) ||
		row.State != "opposite" || row.ReferencePrice != "100.5" || row.OwnerEmail != "op@example.com" ||
		row.ExpectedState != "kept" || row.RuleVersion != "structure-v2" {
		t.Fatalf("row = %+v", row)
	}
	if row.SavedAt != nowFunc() || !row.SavedAt.After(row.BarAt) {
		t.Fatalf("server time = %v, now = %v", row.SavedAt, nowFunc())
	}
	page := request(t, h, http.MethodGet, rec.Header().Get("Location"), false, http.StatusOK)
	requireText(t, page, "이번 세션 기록", "반대 구조 관찰", "100.5")
	// The replay page rejects a second row for the same step.
	dup := postStructure(t, h, action, url.Values{"state": {"kept"}}, http.StatusUnprocessableEntity)
	requireText(t, dup.Body.String(), "이미 이 봉의 상태를 기록했습니다.")
	if len(mem.structureRows) != 1 {
		t.Fatalf("duplicate saved rows = %d", len(mem.structureRows))
	}
	// Next keeps the session start cursor.
	nextURL := practicePageLink(t, page, "다음 봉")
	if !strings.Contains(nextURL, "session="+structureSlotUnix(13)) || !strings.Contains(nextURL, "cursor="+structureSlotUnix(14)) {
		t.Fatalf("next link = %q", nextURL)
	}
	next := request(t, h, http.MethodGet, nextURL, false, http.StatusOK)
	if d := chartJSON(t, next); d.LastT != practiceBase.Add(14*time.Hour).Unix() {
		t.Fatalf("next chart last = %d", d.LastT)
	}
	structureStep := func(slot int, values url.Values) {
		t.Helper()
		link := structureURL("upbit", "KRW-BTC", "1h", structureSlotUnix(13), structureSlotUnix(slot))
		body := request(t, h, http.MethodGet, link, false, http.StatusOK)
		postStructure(t, h, structureFormAction(t, body), values, http.StatusSeeOther)
	}
	structureStep(17, url.Values{"state": {"review"}})
	structureStep(18, url.Values{"state": {"undecided"}})
	structureStep(21, url.Values{"state": {"kept"}})
	if len(mem.structureRows) != 4 {
		t.Fatalf("session rows = %d", len(mem.structureRows))
	}
	for i, want := range []string{"kept", "review", "review", "opposite"} {
		if mem.structureRows[i].ExpectedState != want || mem.structureRows[i].RuleVersion != "structure-v2" {
			t.Fatalf("row %d expected/rule = %q/%q", i, mem.structureRows[i].ExpectedState, mem.structureRows[i].RuleVersion)
		}
	}

	// Grading appears after the session ends (finish) and at End.
	graded := request(t, h, http.MethodGet, structureURL("upbit", "KRW-BTC", "1h", structureSlotUnix(13), structureSlotUnix(21))+"&finish=1", false, http.StatusOK)
	requireText(t, graded, "채점 결과", "단계 4개", "일치 1개", "보류 1개 (별도, 오답 아님)", "불일치 2개",
		`data-step-bar="`+structureSlotUnix(13)+`" data-state="opposite" data-expected="kept"`,
		`data-step-bar="`+structureSlotUnix(17)+`" data-state="review" data-expected="review"`,
		`data-step-bar="`+structureSlotUnix(18)+`" data-state="undecided" data-expected="review"`,
		`data-step-bar="`+structureSlotUnix(21)+`" data-state="kept" data-expected="opposite"`,
		"이른 반대 관찰: 2026-", "늦은 반대 관찰: 2026-", `data-rule="structure-v2"`)
	endPage := request(t, h, http.MethodGet, structureURL("upbit", "KRW-BTC", "1h", structureSlotUnix(13), structureSlotUnix(21)), false, http.StatusOK)
	endLink := practicePageLink(t, endPage, "끝으로")
	atEnd := request(t, h, http.MethodGet, endLink, false, http.StatusOK)
	requireText(t, atEnd, "채점 결과", "마지막 마감 봉", `data-expected="kept"`)
	rejectText(t, atEnd, "data-data-url")

	// A saved step outside the current replay window keeps its saved expected state.
	missingAt := practiceBase.Add(30 * time.Hour)
	mem.structureRows = append(mem.structureRows, predictions.StructurePracticeRow{
		ID: 5, Market: "upbit", Symbol: "KRW-BTC", TF: "1h", OwnerEmail: "op@example.com",
		SessionStart: missingAt, BarAt: missingAt, SavedAt: missingAt.Add(time.Minute),
		State: "kept", ExpectedState: "review", RuleVersion: "structure-v1",
	})
	missing := request(t, h, http.MethodGet, structureURL("upbit", "KRW-BTC", "1h", structureSlotUnix(30), structureSlotUnix(21))+"&finish=1", false, http.StatusOK)
	requireText(t, missing, `data-step-bar="`+strconv.FormatInt(missingAt.Unix(), 10)+`" data-state="kept" data-expected="review" data-rule="structure-v1"`)
}

func TestStructurePracticeRequiresOwnerForSaving(t *testing.T) {
	raw, mem := newStructurePracticeHandler(t)
	link := structureURL("upbit", "KRW-BTC", "1h", structureSlotUnix(13), structureSlotUnix(13))
	page := request(t, raw, http.MethodGet, link, false, http.StatusOK)
	action := structureFormAction(t, page)
	postStructure(t, raw, action, url.Values{"state": {"kept"}}, http.StatusUnauthorized)
	if len(mem.structureRows) != 0 {
		t.Fatalf("anonymous saved rows = %d", len(mem.structureRows))
	}
}
