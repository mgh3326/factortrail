package board

import (
	"html"
	"math/big"
	"strings"
	"testing"
	"time"
)

func TestPatternQuarterKellyGates(t *testing.T) {
	rat := func(text string) *big.Rat {
		t.Helper()
		value, ok := parsePatternRat(text)
		if !ok {
			t.Fatalf("bad rat %q", text)
		}
		return value
	}
	for _, tc := range []struct {
		name   string
		sample int64
		ev, rr *big.Rat
		want   string
	}{
		{"null expectancy", 150, nil, rat("2"), "—"},
		{"null planned rr", 150, rat("0.1"), nil, "—"},
		{"zero planned rr", 150, rat("0.1"), rat("0"), "—"},
		{"thin sample hides size", 99, rat("0.4"), rat("2"), "표본 부족 (99)"},
		{"thin sample with null rr stays null", 99, rat("0.4"), nil, "—"},
		{"sample floor is inclusive", 100, rat("0.1"), rat("2"), "1.25%"},
		{"no edge never sized", 150, rat("0"), rat("2"), "우위 없음"},
		{"negative edge never sized", 150, rat("-0.2"), rat("1.5"), "우위 없음"},
		{"quarter of expectancy over rr", 150, rat("0.06"), rat("3"), "0.50%"},
		{"capped at two percent", 200, rat("0.4"), rat("2"), "2.00% (상한)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := patternQuarterKellyText(tc.sample, tc.ev, tc.rr); got != tc.want {
				t.Fatalf("patternQuarterKellyText(%d) = %q, want %q", tc.sample, got, tc.want)
			}
		})
	}
}

func TestPatternEVTextTwoDecimals(t *testing.T) {
	for _, tc := range []struct {
		value *big.Rat
		want  string
	}{
		{nil, "—"},
		{big.NewRat(2, 5), "0.40R"},
		{big.NewRat(-1, 5), "-0.20R"},
		{big.NewRat(-1, 1000), "0.00R"},
	} {
		if got := patternEVText(tc.value); got != tc.want {
			t.Errorf("patternEVText(%v) = %q, want %q", tc.value, got, tc.want)
		}
	}
}

// storedRowFor returns the screener table row of one symbol.
func storedRowFor(t *testing.T, body, symbol string) string {
	t.Helper()
	for _, row := range strings.Split(section(t, body, "패턴 후보"), "</tr>") {
		if strings.Contains(row, `<th scope="row">`+symbol+"<") {
			return row
		}
	}
	t.Fatalf("no screener row for %s", symbol)
	return ""
}

func TestStoredPatternRowShowsEVAndQuarterKellyPerStop(t *testing.T) {
	now := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	storedTestClock(t, now)
	store := storedTestStore(t)
	snapshot := store.snapshots["kr|1d"]
	snapshot.Stats = []PatternStat{
		// cup_handle/up: tight 0.06R at 3 RR is 0.50%; wide 0.10R at 2 RR is 1.25%.
		{Kind: "cup_handle", Direction: "up", SampleCount: 120,
			ExpectancyRTight: new("0.06"), MedianPlannedRRTight: new("3"),
			ExpectancyRWide: new("0.1"), MedianPlannedRRWide: new("2")},
		// descending_triangle/down: n=99 hides the size; the tight RR is missing.
		{Kind: "descending_triangle", Direction: "down", SampleCount: 99,
			ExpectancyRTight: new("0.4"),
			ExpectancyRWide:  new("0.4"), MedianPlannedRRWide: new("2")},
	}
	store.snapshots["kr|1d"] = snapshot
	h, err := New(&fixture{}, WithPatternStore(store))
	if err != nil {
		t.Fatal(err)
	}
	body := html.UnescapeString(request(t, h, "GET", "/patterns?market=kr&tf=1d&preset=squeeze", false, 200))

	up := storedRowFor(t, body, "SQZUP")
	requireText(t, up, "좁음 0.06R · 넓음 0.10R", "좁음 0.50% · 넓음 1.25%", "예측이 아닙니다 · 표본 n=120")
	requireText(t, body, "<th scope=\"col\">기대값</th>", "<th scope=\"col\">1/4 켈리</th>")

	down := storedRowFor(t, body, "SQZDN")
	requireText(t, down, "좁음 0.40R · 넓음 0.40R", "좁음 — · 넓음 표본 부족 (99)", "예측이 아닙니다 · 표본 n=99")
	// The existing expectancy column keeps its stored text.
	requireText(t, down, "<td>0.4R</td>")
}

func TestStoredPatternRowNoStatShowsDashes(t *testing.T) {
	now := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	storedTestClock(t, now)
	store := storedTestStore(t)
	snapshot := store.snapshots["kr|1d"]
	snapshot.Stats = nil
	store.snapshots["kr|1d"] = snapshot
	h, err := New(&fixture{}, WithPatternStore(store))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/patterns?market=kr&tf=1d&preset=squeeze", false, 200)
	row := storedRowFor(t, body, "SQZUP")
	// Target rate, expectancy, expected value and size are all dashes.
	if got := strings.Count(row, ">—</td>"); got < 4 {
		t.Fatalf("dash cells = %d, want at least 4 in %s", got, row)
	}
	rejectText(t, row, "예측이 아닙니다 · 표본")
}
