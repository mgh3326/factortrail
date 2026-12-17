package predictions

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var lineBase = time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)

func anchorAt(hours int, price string) Anchor {
	return Anchor{At: lineBase.Add(time.Duration(hours) * time.Hour), Price: price}
}

func validTrend() Line {
	return Line{Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: KindTrend, Anchors: []Anchor{anchorAt(0, "100"), anchorAt(4, "108")}, Label: "상승 추세"}
}

func TestLineAnchorCounts(t *testing.T) {
	for kind, want := range map[string]int{KindHorizontal: 1, KindTrend: 2, KindChannel: 3, "ray": 0} {
		if got := AnchorCount(kind); got != want {
			t.Errorf("AnchorCount(%q) = %d, want %d", kind, got, want)
		}
	}
}

func TestLineValidateRefusesWhatTheSchemaWouldRefuse(t *testing.T) {
	good := []Line{
		{Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: KindHorizontal, Anchors: []Anchor{anchorAt(3, "150000000.50")}},
		validTrend(),
		{Symbol: "BINANCE:BTCUSDT", TF: "1h", Kind: KindChannel, Anchors: []Anchor{anchorAt(0, "100"), anchorAt(4, "108"), anchorAt(2, "110")}},
		// A flat trend line is still a line.
		{Symbol: "UPBIT:BTCKRW", TF: "1d", Kind: KindTrend, Anchors: []Anchor{
			{At: lineBase, Price: "5"}, {At: lineBase.Add(48 * time.Hour), Price: "5"}}},
	}
	for i, l := range good {
		if err := l.Validate(); err != nil {
			t.Errorf("good[%d] refused: %v", i, err)
		}
	}
	cases := map[string]func(*Line){
		"symbol shape":      func(l *Line) { l.Symbol = "btckrw" },
		"tf":                func(l *Line) { l.TF = "5m" },
		"kind":              func(l *Line) { l.Kind = "ray" },
		"too few anchors":   func(l *Line) { l.Anchors = l.Anchors[:1] },
		"too many anchors":  func(l *Line) { l.Anchors = append(l.Anchors, anchorAt(5, "1")) },
		"unaligned time":    func(l *Line) { l.Anchors[0].At = l.Anchors[0].At.Add(time.Minute) },
		"fractional second": func(l *Line) { l.Anchors[0].At = l.Anchors[0].At.Add(time.Millisecond) },
		"zero time":         func(l *Line) { l.Anchors[0].At = time.Time{} },
		"zero price":        func(l *Line) { l.Anchors[1].Price = "0" },
		"negative price":    func(l *Line) { l.Anchors[1].Price = "-1" },
		"exponent price":    func(l *Line) { l.Anchors[1].Price = "1e3" },
		"float junk price":  func(l *Line) { l.Anchors[1].Price = "NaN" },
		"same time":         func(l *Line) { l.Anchors[1].At = l.Anchors[0].At },
		"reversed time":     func(l *Line) { l.Anchors[0], l.Anchors[1] = l.Anchors[1], l.Anchors[0] },
		"long label":        func(l *Line) { l.Label = strings.Repeat("선", MaxLabel+1) },
	}
	for name, mutate := range cases {
		l := validTrend()
		l.Anchors = append([]Anchor(nil), l.Anchors...)
		mutate(&l)
		if err := l.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	// 200 characters of a multi-byte script is within the limit.
	l := validTrend()
	l.Label = strings.Repeat("선", MaxLabel)
	if err := l.Validate(); err != nil {
		t.Errorf("200-character label refused: %v", err)
	}
}

func TestChannelThirdAnchorMustHaveWidth(t *testing.T) {
	// Base line 100 at hour 0 to 108 at hour 4: slope 2 per hour. At hour 2 it
	// is 104.
	channel := func(price string) Line {
		return Line{Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: KindChannel, Anchors: []Anchor{anchorAt(0, "100"), anchorAt(4, "108"), anchorAt(2, price)}}
	}
	if err := channel("104").Validate(); !errors.Is(err, ErrInvalid) {
		t.Errorf("third anchor on the base line: err = %v, want ErrInvalid", err)
	}
	if err := channel("104.00").Validate(); !errors.Is(err, ErrInvalid) {
		t.Errorf("third anchor on the base line (scale differs): err = %v, want ErrInvalid", err)
	}
	for _, price := range []string{"104.01", "103.99", "110"} {
		if err := channel(price).Validate(); err != nil {
			t.Errorf("third anchor %s: %v", price, err)
		}
	}
	// A third anchor outside the base line's time span is on the line too.
	l := channel("0")
	l.Anchors[2] = anchorAt(6, "112")
	if err := l.Validate(); !errors.Is(err, ErrInvalid) {
		t.Errorf("third anchor on the extended base line: err = %v, want ErrInvalid", err)
	}
}

func TestNormalizedOrdersTheBaseAnchorsAndLeavesTheCallerAlone(t *testing.T) {
	l := validTrend()
	l.Anchors = []Anchor{anchorAt(4, "108"), anchorAt(0, "100")}
	n := l.Normalized()
	if !n.Anchors[0].At.Before(n.Anchors[1].At) || n.Anchors[0].Price != "100" {
		t.Errorf("normalized = %+v", n.Anchors)
	}
	if l.Anchors[0].Price != "108" {
		t.Error("Normalized changed the caller's slice")
	}
	ch := Line{Kind: KindChannel, Anchors: []Anchor{anchorAt(4, "108"), anchorAt(0, "100"), anchorAt(9, "7")}}.Normalized()
	if ch.Anchors[0].Price != "100" || ch.Anchors[1].Price != "108" || ch.Anchors[2].Price != "7" {
		t.Errorf("channel third anchor moved: %+v", ch.Anchors)
	}
	h := Line{Kind: KindHorizontal, Anchors: []Anchor{anchorAt(4, "108")}}.Normalized()
	if len(h.Anchors) != 1 {
		t.Errorf("horizontal = %+v", h.Anchors)
	}
}

func TestReplayLineValidateRequiresPastPointAndAnchorsAtOrBeforeIt(t *testing.T) {
	at := anchorAt(4, "108").At
	l := validTrend()
	l.ReplayAsOf = &at
	if err := l.Validate(); err != nil {
		t.Errorf("anchor at as_of refused: %v", err)
	}
	before := at.Add(-time.Second)
	l.ReplayAsOf = &before
	if err := l.Validate(); !errors.Is(err, ErrInvalid) {
		t.Errorf("anchor after as_of: err = %v, want ErrInvalid", err)
	}
	floor := time.Date(2017, 1, 1, 0, 0, 0, 0, time.UTC)
	l = Line{Symbol: "UPBIT:BTCKRW", TF: "1d", Kind: KindHorizontal, Anchors: []Anchor{{At: floor.Add(-24 * time.Hour), Price: "1"}}, ReplayAsOf: &floor}
	if err := l.Validate(); err != nil {
		t.Errorf("as_of at floor refused: %v", err)
	}
	old := floor.Add(-time.Second)
	l.ReplayAsOf = &old
	if err := l.Validate(); !errors.Is(err, ErrInvalid) {
		t.Errorf("as_of before 2017-01-01: err = %v, want ErrInvalid", err)
	}
}

func TestLineFilterValidate(t *testing.T) {
	if err := (LineFilter{Symbol: "UPBIT:BTCKRW", TF: "1h", Limit: 5}).Validate(); err != nil {
		t.Errorf("valid filter refused: %v", err)
	}
	for _, mode := range []string{"", LineModeLive, LineModeReplay, LineModeAll} {
		if err := (LineFilter{Mode: mode}).Validate(); err != nil {
			t.Errorf("mode %q refused: %v", mode, err)
		}
	}
	for name, f := range map[string]LineFilter{
		"symbol": {Symbol: "x"}, "tf": {TF: "5m"}, "mode": {Mode: "both"}, "negative limit": {Limit: -1}, "big limit": {Limit: MaxListLimit + 1},
	} {
		if err := f.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

// The embedded migrations stay in order, and the lines migration names the
// constraints the Go side relies on.
func TestLinesMigrationIsEmbedded(t *testing.T) {
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, m := range all {
		if m.Version == "0003_chart_lines" {
			found = true
			for _, want := range []string{"chart_lines_anchors", "chart_lines_aligned", "chart_lines_channel_width", "chart_lines_retire_only", "chart_lines_no_delete"} {
				if !strings.Contains(m.SQL, want) {
					t.Errorf("0003 does not define %s", want)
				}
			}
		}
		if m.Version == "0016_chart_lines_replay_as_of" {
			for _, want := range []string{"ADD COLUMN replay_as_of", "chart_lines_replay_as_of", "NEW.replay_as_of", "OLD.replay_as_of"} {
				if !strings.Contains(m.SQL, want) {
					t.Errorf("0016 does not define %s", want)
				}
			}
		}
	}
	if !found || len(all) < 2 || all[0].Version >= all[1].Version {
		t.Errorf("migrations = %v", all)
	}
}
