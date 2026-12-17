package predictions

import (
	"strings"
	"testing"
	"time"
)

func TestTwelveHourLinesAndPositionsButNotPredictions(t *testing.T) {
	line := validTrend()
	line.TF = "12h"
	line.Anchors = []Anchor{{At: time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), Price: "1"}, {At: time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC), Price: "2"}}
	if err := line.Validate(); err != nil {
		t.Fatalf("12h line refused: %v", err)
	}
	if err := (LineFilter{TF: "12h"}).Validate(); err != nil {
		t.Fatalf("12h filter refused: %v", err)
	}
	line.Anchors[1].At = line.Anchors[1].At.Add(-4 * time.Hour)
	if err := line.Validate(); err == nil {
		t.Fatal("an anchor off the 12h grid was accepted")
	}
	event := openEvent()
	event.TF = "12h"
	if err := event.Validate(); err != nil {
		t.Fatalf("12h position refused: %v", err)
	}
	if _, ok := Timeframes["12h"]; ok {
		t.Fatal("predictions and trade plans were not widened")
	}
}

func TestChartTimeframeMigrationIsEmbedded(t *testing.T) {
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.Version != "0019_chart_timeframes" {
			continue
		}
		for _, table := range timeframeTables {
			if !strings.Contains(m.SQL, "ALTER TABLE factortrail."+table+"\n") {
				t.Errorf("0019 does not widen %s", table)
			}
		}
		if _, err := migrationFiles.ReadFile("migrations/down/0019_chart_timeframes.sql"); err != nil {
			t.Error(err)
		}
		return
	}
	t.Fatal("0019_chart_timeframes is not embedded")
}

// timeframeTables are the tables whose timeframe check 0019 widens.
var timeframeTables = []string{"chart_practice", "chart_practice_cup_handle", "chart_practice_diamond",
	"chart_practice_double", "chart_practice_fakeout", "chart_lines", "position_events"}
