package predictions

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func validPracticeBox() Line {
	cursor := lineBase.Add(6 * time.Hour)
	return Line{
		Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: KindBox,
		Anchors:          []Anchor{anchorAt(1, "100"), anchorAt(4, "90")},
		PracticeCursorAt: &cursor,
	}
}

func TestPracticeLineValidate(t *testing.T) {
	if AnchorCount(KindBox) != 2 {
		t.Fatalf("AnchorCount(box) = %d, want 2", AnchorCount(KindBox))
	}
	if err := validPracticeBox().Validate(); err != nil {
		t.Errorf("valid practice box refused: %v", err)
	}
	// Box anchors are normalized into time order like a trend line.
	reversed := validPracticeBox()
	reversed.Anchors[0], reversed.Anchors[1] = reversed.Anchors[1], reversed.Anchors[0]
	if got := reversed.Normalized(); !got.Anchors[0].At.Before(got.Anchors[1].At) || got.Anchors[0].Price != "100" {
		t.Errorf("normalized box = %+v", got.Anchors)
	}
	horizontal := Line{
		Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: KindHorizontal,
		Anchors:          []Anchor{anchorAt(2, "100")},
		PracticeCursorAt: validPracticeBox().PracticeCursorAt,
	}
	if err := horizontal.Validate(); err != nil {
		t.Errorf("valid practice horizontal refused: %v", err)
	}
	cases := map[string]func(*Line){
		"flat box":            func(l *Line) { l.Anchors[1].Price = "100" },
		"practice trend":      func(l *Line) { l.Kind = KindTrend },
		"practice channel":    func(l *Line) { l.Kind = KindChannel; l.Anchors = append(l.Anchors, anchorAt(2, "110")) },
		"anchor after cursor": func(l *Line) { l.Anchors[1] = anchorAt(7, "90") },
		"cursor not aligned":  func(l *Line) { at := l.PracticeCursorAt.Add(30 * time.Minute); l.PracticeCursorAt = &at },
		"zero cursor":         func(l *Line) { at := time.Time{}; l.PracticeCursorAt = &at },
		"before floor":        func(l *Line) { at := time.Date(2016, 12, 31, 23, 0, 0, 0, time.UTC); l.PracticeCursorAt = &at },
		"replay and practice": func(l *Line) { at := anchorAt(5, "90").At; l.ReplayAsOf = &at },
	}
	for name, mutate := range cases {
		l := validPracticeBox()
		l.Anchors = append([]Anchor(nil), l.Anchors...)
		mutate(&l)
		if err := l.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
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
			"ADD COLUMN practice_cursor_at", "chart_lines_practice_cursor", "chart_lines_box_width",
			"NEW.practice_cursor_at", "OLD.practice_cursor_at", "'box'",
		} {
			if !strings.Contains(m.SQL, want) {
				t.Errorf("0035 does not define %s", want)
			}
		}
	}
	if !found {
		t.Fatal("0035_chart_lines_practice is not embedded")
	}
}
