package predictions

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func validPracticeBox() PracticeLine {
	return PracticeLine{
		Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: KindBox,
		Anchors:  []Anchor{anchorAt(1, "100"), anchorAt(4, "90")},
		CursorAt: lineBase.Add(6 * time.Hour),
	}
}

func TestPracticeLineValidate(t *testing.T) {
	if PracticeLineAnchorCount(KindBox) != 2 || PracticeLineAnchorCount(KindHorizontal) != 1 || PracticeLineAnchorCount(KindTrend) != 0 {
		t.Fatal("practice line anchor counts are wrong")
	}
	if err := validPracticeBox().Validate(); err != nil {
		t.Errorf("valid practice box refused: %v", err)
	}
	// Box anchors are normalized into time order.
	reversed := validPracticeBox()
	reversed.Anchors[0], reversed.Anchors[1] = reversed.Anchors[1], reversed.Anchors[0]
	if got := reversed.Normalized(); !got.Anchors[0].At.Before(got.Anchors[1].At) || got.Anchors[0].Price != "100" {
		t.Errorf("normalized box = %+v", got.Anchors)
	}
	horizontal := PracticeLine{
		Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: KindHorizontal,
		Anchors:  []Anchor{anchorAt(2, "100")},
		CursorAt: lineBase.Add(6 * time.Hour),
	}
	if err := horizontal.Validate(); err != nil {
		t.Errorf("valid practice horizontal refused: %v", err)
	}
	cases := map[string]func(*PracticeLine){
		"flat box":            func(l *PracticeLine) { l.Anchors[1].Price = "100" },
		"practice trend":      func(l *PracticeLine) { l.Kind = KindTrend },
		"practice channel":    func(l *PracticeLine) { l.Kind = KindChannel; l.Anchors = append(l.Anchors, anchorAt(2, "110")) },
		"anchor after cursor": func(l *PracticeLine) { l.Anchors[1] = anchorAt(7, "90") },
		"cursor not aligned":  func(l *PracticeLine) { l.CursorAt = l.CursorAt.Add(30 * time.Minute) },
		"zero cursor":         func(l *PracticeLine) { l.CursorAt = time.Time{} },
		"before floor":        func(l *PracticeLine) { l.CursorAt = time.Date(2016, 12, 31, 23, 0, 0, 0, time.UTC) },
		"no cursor":           func(l *PracticeLine) { l.CursorAt = time.Time{} },
	}
	for name, mutate := range cases {
		l := validPracticeBox()
		l.Anchors = append([]Anchor(nil), l.Anchors...)
		mutate(&l)
		if err := l.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	// Box is not a live chart line kind.
	live := Line{Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: KindBox, Anchors: []Anchor{anchorAt(1, "100"), anchorAt(4, "90")}}
	if err := live.Validate(); !errors.Is(err, ErrInvalid) {
		t.Errorf("live box line: err = %v, want ErrInvalid", err)
	}
}

func TestPracticeLineMigrationIsEmbedded(t *testing.T) {
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, m := range all {
		if m.Version != "0035_chart_lines_practice" {
			continue
		}
		found = true
		for _, want := range []string{
			"CREATE TABLE factortrail.chart_practice_lines",
			"practice_cursor_at timestamptz NOT NULL",
			"chart_practice_lines_cursor", "chart_practice_lines_retire_only",
			"NEW.practice_cursor_at", "OLD.practice_cursor_at",
		} {
			if !strings.Contains(m.SQL, want) {
				t.Errorf("0035 does not define %s", want)
			}
		}
		// Rollback isolation: the live chart_lines table and its readers stay untouched.
		for _, forbidden := range []string{
			"ALTER TABLE factortrail.chart_lines", "INSERT INTO factortrail.chart_lines",
			"chart_lines_practice_cursor", "chart_lines_kind",
		} {
			if strings.Contains(m.SQL, forbidden) {
				t.Errorf("0035 touches the live chart_lines table: %s", forbidden)
			}
		}
	}
	if !found {
		t.Fatal("0035_chart_lines_practice is not embedded")
	}
}

// Later migrations' tests roll back every newer migration (rollbackAfter), so
// 0035 must ship a down script that drops its table and every function it adds.
func TestPracticeLineMigrationShipsDownScript(t *testing.T) {
	down, err := migrationFiles.ReadFile("migrations/down/0035_chart_lines_practice.sql")
	if err != nil {
		t.Fatalf("0035 has no down script: %v", err)
	}
	for _, want := range []string{
		"DROP TABLE factortrail.chart_practice_lines;",
		"DROP FUNCTION factortrail.chart_practice_lines_stamp();",
		"DROP FUNCTION factortrail.chart_practice_lines_retire_only();",
		"DROP FUNCTION factortrail.chart_practice_lines_no_delete();",
		"cannot be reversed while records exist",
	} {
		if !strings.Contains(string(down), want) {
			t.Errorf("0035 down script lacks %q", want)
		}
	}
}

func TestServiceDocGrantsPracticeLinesToServe(t *testing.T) {
	doc, err := os.ReadFile("../../../docs/service.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"GRANT SELECT, INSERT ON factortrail.chart_practice_lines TO ft_serve;",
		"GRANT UPDATE (retired_at) ON factortrail.chart_practice_lines TO ft_serve;",
	} {
		if !strings.Contains(string(doc), want) {
			t.Errorf("docs/service.md is missing %q", want)
		}
	}
}

func TestPracticeLineAllowsWholeSecondsBetweenBars(t *testing.T) {
	line := validPracticeBox()
	line.Anchors[0].At = line.Anchors[0].At.Add(10 * time.Minute)
	line.Anchors[1].At = line.Anchors[0].At.Add(time.Second)
	if err := line.Validate(); err != nil {
		t.Fatalf("between-bar anchors refused: %v", err)
	}
	line.Anchors[1].At = line.Anchors[1].At.Add(time.Millisecond)
	if err := line.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("fractional-second anchor = %v, want ErrInvalid", err)
	}
}
