package board

import (
	"math/big"
	"testing"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func TestPracticeDoubleEntriesAndManagement(t *testing.T) {
	row := predictions.PracticeRow{Market: "upbit", Direction: "bull", CursorAt: practiceBase, Deadline: 14}
	neck := big.NewRat(100, 1)
	levels := chartseries.DoublePriceLevels{
		Stop: big.NewRat(90, 1), MinTarget: big.NewRat(105, 1), MaxTarget: big.NewRat(110, 1),
	}
	bars := []chartBar{
		practiceTestBar(0, "100", "95", "99"),
		practiceTestBar(1, "104", "98", "100"),
		practiceTestBar(2, "103", "99", "101"),
		practiceTestBar(3, "104", "99", "102"),
		practiceTestBar(4, "106", "103", "105"),
		practiceTestBar(5, "108", "101", "104"),
		practiceTestBar(6, "111", "103", "110"),
	}
	out, event := observePracticeDouble(row, bars, bars[6].End, true, neck, levels)
	if event.Key != "evaluated" ||
		out.Break.Fill.At != bars[3].At || out.Break.Entry != "102" || out.Break.Exit.Key != "break_even" || out.Break.R != "0.125" ||
		out.Retest.Fill.At != bars[3].At || out.Retest.Entry != "100" || out.Retest.Exit.Key != "max_target" || out.Retest.R != "0.75" {
		t.Fatalf("filled outcomes: %+v, event %+v", out, event)
	}

	bars[3].LowS = "100"
	for i := len(bars); i <= 13; i++ {
		bars = append(bars, practiceTestBar(i, "111", "100", "109"))
	}
	out, event = observePracticeDouble(row, bars, bars[len(bars)-1].End, true, neck, levels)
	if event.Key != "evaluated" || out.Retest.Fill.Key != "retest_unfilled" || out.Retest.Fill.At != bars[12].At || out.Retest.R != "" {
		t.Fatalf("unfilled outcomes: %+v, event %+v", out, event)
	}
}
