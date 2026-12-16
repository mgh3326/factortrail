package board

import (
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func tdTestBar(hour int, open, high, low, close string) chartBar {
	at := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC).Add(time.Duration(hour) * time.Hour)
	return chartBar{At: at, End: at.Add(time.Hour), OpenS: open, HighS: high, LowS: low, CloseS: close, Known: true, Follows: true}
}

func tdTestRow() predictions.TopDownPracticeRow {
	trigger := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	return predictions.TopDownPracticeRow{
		Market: "binance", Symbol: "BTCUSDT", HTF: "1d", ZoneTF: "4h", TriggerTF: "1h",
		TriggerAt: trigger, Direction: "bull", Entry: "101", Stop: "99", Target: "105", Target2: "107",
		Deadline: 4,
	}
}

func TestTopDownOutcomeHidesBarsAfterTriggerClose(t *testing.T) {
	row := tdTestRow()
	bars := []chartBar{
		tdTestBar(0, "102", "104", "100", "103"),
		tdTestBar(1, "103", "108", "102", "107"),
	}
	out := observeTopDown(row, bars, bars[0].End, false)
	if out.Event.Key != "pending" || out.EntryFilled || out.exactR != nil {
		t.Fatalf("future bar visible before trigger close: %+v", out)
	}
}

func TestTopDownOutcomeHalfAtTargetOneThenBreakevenStop(t *testing.T) {
	row := tdTestRow()
	bars := []chartBar{
		tdTestBar(0, "102", "104", "100", "103"), // trigger bar
		tdTestBar(1, "103", "104", "100", "102"), // limit fills at 101
		tdTestBar(2, "102", "105", "101", "104"), // half exits at T1
		tdTestBar(3, "104", "104", "100", "101"), // remaining half stops at entry
	}
	out := observeTopDown(row, bars, bars[3].End, false)
	if out.Event.Key != "tp1_then_stop" || !out.EntryFilled || !out.Target1Hit || !out.StopHit || out.R != "1.00" {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestTopDownOutcomeSameBarStopAndTargetIsAmbiguous(t *testing.T) {
	row := tdTestRow()
	bars := []chartBar{
		tdTestBar(0, "102", "104", "100", "103"),
		tdTestBar(1, "103", "104", "100", "102"),
		tdTestBar(2, "102", "105", "98", "100"),
	}
	out := observeTopDown(row, bars, bars[2].End, false)
	if out.Event.Key != "stopped" || !out.Ambiguous || !out.StopHit || out.R != "-1.00" {
		t.Fatalf("ambiguous same-bar outcome = %+v", out)
	}
}

func TestTopDownOutcomeTargetTwoUsesBothHalves(t *testing.T) {
	row := tdTestRow()
	bars := []chartBar{
		tdTestBar(0, "102", "104", "100", "103"),
		tdTestBar(1, "103", "104", "100", "102"),
		tdTestBar(2, "102", "108", "101", "107"),
	}
	out := observeTopDown(row, bars, bars[2].End, false)
	if out.Event.Key != "tp1_then_tp2" || !out.Target1Hit || !out.Target2Hit || out.StopHit || out.R != "2.50" {
		t.Fatalf("target-two outcome = %+v", out)
	}
}

func TestTopDownOutcomeDeadlineExitOnClose(t *testing.T) {
	row := tdTestRow()
	row.Target2 = ""
	bars := []chartBar{
		tdTestBar(0, "102", "104", "100", "103"),
		tdTestBar(1, "103", "104", "100", "102"),
		tdTestBar(2, "102", "103", "100.5", "101.5"),
		tdTestBar(3, "101.5", "103", "100.5", "102"),
		tdTestBar(4, "102", "103", "100.5", "103"),
	}
	out := observeTopDown(row, bars, bars[4].End, false)
	if out.Event.Key != "deadline_exit" || !out.EntryFilled || out.Target1Hit || out.StopHit || out.R != "1.00" {
		t.Fatalf("deadline outcome = %+v", out)
	}
}

func TestTopDownOutcomeNotEnteredAndBearR(t *testing.T) {
	row := tdTestRow()
	row.Entry = "100"
	row.Deadline = 1
	bars := []chartBar{
		tdTestBar(0, "102", "104", "100.5", "103"),
		tdTestBar(1, "103", "104", "100.5", "102"),
	}
	out := observeTopDown(row, bars, bars[1].End, true)
	if out.Event.Key != "not_entered" || out.EntryFilled || out.R != "0.00" {
		t.Fatalf("not-entered outcome = %+v", out)
	}

	bear := tdTestRow()
	bear.Direction, bear.Entry, bear.Stop, bear.Target, bear.Target2 = "bear", "101", "103", "97", "95"
	bearBars := []chartBar{
		tdTestBar(0, "100", "102", "99", "101"),
		tdTestBar(1, "101", "102", "94", "95"),
	}
	out = observeTopDown(bear, bearBars, bearBars[1].End, true)
	if out.Event.Key != "tp1_then_tp2" || out.R != "2.50" {
		t.Fatalf("bear outcome = %+v", out)
	}
}

func TestTopDownOutcomeUnknownOrGapIsUnavailable(t *testing.T) {
	row := tdTestRow()
	bars := []chartBar{
		tdTestBar(0, "102", "104", "100", "103"),
		tdTestBar(1, "103", "104", "100", "102"),
		tdTestBar(2, "102", "103", "100.5", "101"),
	}
	bars[2].Known = false
	out := observeTopDown(row, bars, bars[2].End, true)
	if out.Event.Key != "unavailable" || out.R != "" {
		t.Fatalf("unknown outcome = %+v", out)
	}
}

func TestTopDownTrendState(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	pivot := func(kind, price string, day int) chartseries.Pivot {
		return chartseries.Pivot{Kind: kind, Price: price, At: at.Add(time.Duration(day) * 24 * time.Hour), ConfirmedAt: at.Add(time.Duration(day+1) * 24 * time.Hour)}
	}
	up := []chartseries.Pivot{pivot("high", "10", 1), pivot("high", "12", 3), pivot("low", "8", 2), pivot("low", "9", 4)}
	down := []chartseries.Pivot{pivot("high", "12", 1), pivot("high", "10", 3), pivot("low", "9", 2), pivot("low", "8", 4)}
	if got := topDownTrendState(up, at.Add(5*24*time.Hour)); got != "up" {
		t.Fatalf("up state = %q", got)
	}
	if got := topDownTrendState(down, at.Add(5*24*time.Hour)); got != "down" {
		t.Fatalf("down state = %q", got)
	}
	if got := topDownTrendState(up[:2], at.Add(5*24*time.Hour)); got != "range" {
		t.Fatalf("insufficient pivots state = %q", got)
	}
	late := append([]chartseries.Pivot{}, up...)
	late[1].ConfirmedAt = at.Add(10 * 24 * time.Hour)
	if got := topDownTrendState(late, at.Add(5*24*time.Hour)); got != "range" {
		t.Fatalf("unconfirmed pivot visible before cutoff: %q", got)
	}
}

func TestTopDownOutcomeMovesStopWhenOpenHitsFirstTarget(t *testing.T) {
	row := tdTestRow()
	bars := []chartBar{
		tdTestBar(0, "102", "104", "100", "103"),
		tdTestBar(1, "103", "104", "100", "102"),
		tdTestBar(2, "105", "108", "100", "106"),
	}
	out := observeTopDown(row, bars, bars[2].End, true)
	if !out.Target1Hit || out.Target2Hit || !out.StopHit || !out.Ambiguous || out.R != "1.00" {
		t.Fatalf("T1 at open moves the stop before either wick: %+v", out)
	}
}

func TestTopDownOutcomeOpeningStopCancelsUnfilledEntry(t *testing.T) {
	row := tdTestRow()
	for _, open := range []string{"99", "98"} {
		t.Run(open, func(t *testing.T) {
			bars := []chartBar{
				tdTestBar(0, "102", "104", "100", "103"),
				tdTestBar(1, open, "108", "97", "106"),
			}
			out := observeTopDown(row, bars, bars[1].End, true)
			if out.Event.Key != "stopped" || out.EntryFilled || !out.StopHit || out.Ambiguous || out.R != "0.00" {
				t.Fatalf("stop at open cancels the unfilled entry: %+v", out)
			}
		})
	}
}
