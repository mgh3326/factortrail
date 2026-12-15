package boarddata

import (
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/chartseries"
)

func TestStoredDiamondVolumeWindowAndMeans(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	breakout := start.AddDate(0, 0, 9)
	event := board.PatternEvent{
		Kind: chartseries.PatternDiamondTop, StartAt: start, BreakoutAt: &breakout,
		Anchors: []byte(`{"upper_apex_date":"2026-12-04T00:00:00+00:00","lower_apex_date":"2026-12-06T00:00:00+00:00"}`),
	}
	apex, ok := storedDiamondApex(event)
	if !ok || !apex.Equal(start.AddDate(0, 0, 5)) {
		t.Fatalf("stored volume split = %v, %v", apex, ok)
	}
	breakout = apex
	if _, ok := storedDiamondApex(event); ok {
		t.Fatal("accepted an apex on the breakout")
	}
	expansion, contraction, last := "42", "20", "9"
	if got := chartseries.DiamondVolumeLabel(diamondVolumeMean(&expansion, 6), diamondVolumeMean(&contraction, 3), diamondVolumeMean(&last, 1)); got != chartseries.DiamondVolumeSequence {
		t.Fatalf("volume label = %q", got)
	}
	if got := chartseries.DiamondVolumeLabel(diamondVolumeMean(&expansion, 6), diamondVolumeMean(nil, 3), diamondVolumeMean(&last, 1)); got != chartseries.DiamondVolumeUnknown {
		t.Fatalf("missing phase label = %q", got)
	}
}
