package board

import (
	"math/big"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A complete row carries data.N.missing_reason=not_applicable (AT retro/v1), which
// says nothing is missing: it must not become a note. The other per-row unknowns
// are counted once per reason, and the non-row unknowns keep their own line.
func TestChartUnknownNotesDropNotApplicableAndCountRows(t *testing.T) {
	unknowns := []chartUnknown{
		{Field: "data.0.missing_reason", Reason: "not_applicable"},
		{Field: "data.1.missing_reason", Reason: "not_applicable"},
		{Field: "data.2.reason", Reason: "not_applicable"},
		{Field: "data.4.missing_reason", Reason: "missing_data"},
		{Field: "data.5.missing_reason", Reason: "unavailable"},
		{Field: "data.6.missing_reason", Reason: "missing_data"},
		{Field: "data", Reason: "stale"},
	}
	got := chartUnknownNotes(unknowns)
	want := []string{
		"미수집/불명 · data · 오래됨",
		"미수집/불명 · 행 2개 · 봉 누락",
		"미수집/불명 · 행 1개 · 조회 불가",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("notes = %q, want %q", got, want)
	}
}

// A thousand not_applicable rows leave no note at all.
func TestChartUnknownNotesAreEmptyForCompleteRows(t *testing.T) {
	var unknowns []chartUnknown
	for i := 0; i < 1000; i++ {
		unknowns = append(unknowns, chartUnknown{Field: "data." + strconv.Itoa(i) + ".missing_reason", Reason: "not_applicable"})
	}
	if got := chartUnknownNotes(unknowns); len(got) != 0 {
		t.Errorf("notes = %q, want none", got)
	}
}

// The filter anchors the field name: a longer field with the same prefix is a
// real unknown, and is counted, not dropped.
func TestChartUnknownNotesAnchorTheRowField(t *testing.T) {
	got := chartUnknownNotes([]chartUnknown{{Field: "data.3.missing_reason.extra", Reason: "not_applicable"}})
	if len(got) != 1 || !strings.Contains(got[0], "행 1개") {
		t.Errorf("notes = %q, want one counted row line", got)
	}
}

func levelRow(name string, price int64) statusPivot {
	return statusPivot{price: big.NewRat(price, 1), row: chartStatusRow{Name: name}}
}

func levelNames(rows []statusPivot) []string {
	var names []string
	for _, r := range rows {
		names = append(names, r.row.Name)
	}
	return names
}

// Ten confirmed levels 1..10 around a close of 5.5: the nearest three above (6,7,8)
// and three below (5,4,3) are shown; 1, 2, 9 and 10 wait in the collapsed list.
func TestNearestLevelsShowThreeEitherSideOfTheClose(t *testing.T) {
	var rows []statusPivot
	for p := int64(10); p >= 1; p-- {
		rows = append(rows, levelRow(strconv.FormatInt(p, 10), p))
	}
	last := big.NewRat(11, 2)
	near, far := nearestLevels(rows, last, levelsEachSide)
	if got, want := levelNames(near), []string{"8", "7", "6", "5", "4", "3"}; !reflect.DeepEqual(got, want) {
		t.Errorf("near = %v, want %v (price order kept)", got, want)
	}
	if got, want := levelNames(far), []string{"10", "9", "2", "1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("far = %v, want %v", got, want)
	}
}

// A level equal to the close counts as below. Counted as above it would take the
// above slots (5, 6, 8) and push 2 out of the nearest; counted as below only 2 waits.
func TestNearestLevelsCountAnEqualLevelAsBelow(t *testing.T) {
	rows := []statusPivot{levelRow("8", 8), levelRow("6", 6), levelRow("5", 5), levelRow("4", 4), levelRow("3", 3), levelRow("2", 2)}
	near, far := nearestLevels(rows, big.NewRat(5, 1), levelsEachSide)
	if got, want := levelNames(near), []string{"8", "6", "5", "4", "3"}; !reflect.DeepEqual(got, want) {
		t.Errorf("near = %v, want %v", got, want)
	}
	if got, want := levelNames(far), []string{"2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("far = %v, want %v", got, want)
	}
}

// A side with fewer than three levels shows them all; the other side still keeps
// only its three nearest.
func TestNearestLevelsWhenOneSideIsShort(t *testing.T) {
	rows := []statusPivot{levelRow("20", 20), levelRow("1", 1), levelRow("2", 2), levelRow("3", 3), levelRow("4", 4)}
	near, far := nearestLevels(rows, big.NewRat(10, 1), levelsEachSide)
	if got, want := levelNames(near), []string{"20", "2", "3", "4"}; !reflect.DeepEqual(got, want) {
		t.Errorf("near = %v, want %v", got, want)
	}
	if got, want := levelNames(far), []string{"1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("far = %v, want %v", got, want)
	}
}

// Without a known last close there is no side to measure from, so nothing is hidden.
func TestNearestLevelsHideNothingWithoutAClose(t *testing.T) {
	rows := []statusPivot{levelRow("1", 1), levelRow("2", 2), levelRow("3", 3), levelRow("4", 4)}
	near, far := nearestLevels(rows, nil, levelsEachSide)
	if len(near) != 4 || far != nil {
		t.Errorf("near = %v far = %v, want all four shown", levelNames(near), levelNames(far))
	}
}

// lastClose is the close of the latest closed bar that has one.
func TestLastCloseSkipsBarsWithoutAPrice(t *testing.T) {
	closed := []barClose{{Close: big.NewRat(1, 1)}, {Close: big.NewRat(7, 1)}, {Close: nil}}
	if got := lastClose(closed); got == nil || got.Cmp(big.NewRat(7, 1)) != 0 {
		t.Errorf("lastClose = %v, want 7", got)
	}
	if got := lastClose([]barClose{{Close: nil}}); got != nil {
		t.Errorf("lastClose = %v, want nil", got)
	}
}

// Eight confirmed levels around a last close of 64,700,000: the three nearest on
// each side stay in the level table; the two farthest wait in the collapsed list.
func TestChartLevelTableCollapsesLevelsBeyondTheNearestThree(t *testing.T) {
	u := newChartUpstream(t)
	prices := []string{"62000000", "63000000", "63500000", "64000000", "65000000", "65500000", "66000000", "67000000"}
	start := time.Date(2025, 12, 30, 0, 0, 0, 0, time.UTC)
	var rows []string
	for _, price := range prices {
		for _, high := range []string{"61000000", "61000000", price, "61000000", "61000000"} {
			rows = append(rows, chartBarJSON(start, "60500000", high, "60000000", "60500000", ""))
			start = start.Add(time.Hour)
		}
	}
	u.bars = "[" + strings.Join(rows, ",") + "," + chartBarJSON(time.Date(2026, 1, 2, 11, 0, 0, 0, time.UTC), "64600000", "64800000", "64500000", "64700000", "") + "]"
	body := request(t, chartHandler(t, u), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	more := strings.Index(body, `<details class="chart-more">`)
	if more < 0 {
		t.Fatalf("no collapsed level list in the chart panel")
	}
	requireText(t, body, "나머지 2개 수준 펼치기")
	shown, rest := body[:more], body[more:]
	for _, price := range []string{"63,000,000", "63,500,000", "64,000,000", "65,000,000", "65,500,000", "66,000,000"} {
		if !strings.Contains(shown, "<td>"+price+"</td>") {
			t.Errorf("level %s is not in the level table", price)
		}
	}
	for _, price := range []string{"62,000,000", "67,000,000"} {
		if strings.Contains(shown, "<td>"+price+"</td>") || !strings.Contains(rest, "<td>"+price+"</td>") {
			t.Errorf("level %s should sit in the collapsed list only", price)
		}
	}
}
