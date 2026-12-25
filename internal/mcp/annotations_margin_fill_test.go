package mcp

import (
	"reflect"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

// A margin bar whose fill failed is left out, and the reply says so with
// annotationMarginNote (hk 10751). Leaving the same bar out with a successful
// fill gives the same lists and no note.
func TestChartAnnotationsFailedMarginFillIsNoted(t *testing.T) {
	cutoff := time.Date(2026, 3, 20, 3, 0, 0, 0, time.UTC)
	annotationsNow(t, cutoff)
	for _, c := range []struct {
		name string
		tf   string
		// the slot the chart API answers for the margin bar: the bar's open for a
		// direct 1h read, a minute inside it for a 15m read folded from minutes.
		slot func(open time.Time) time.Time
	}{
		{"direct 1h", "1h", func(open time.Time) time.Time { return open }},
		{"15m folded from minutes", "15m", func(open time.Time) time.Time { return open.Add(3 * time.Minute) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			step := map[string]time.Duration{"1h": time.Hour, "15m": 15 * time.Minute}[c.tf]
			// UTC: slotAPI looks its statuses up by time.Time value.
			margin := board.AnnotationFrom("upbit", c.tf, cutoff).UTC().Add(-step)
			args := map[string]any{"symbol": "UPBIT:BTCKRW", "tf": c.tf, "cutoff": cutoff.Format(time.RFC3339), "limit": 50}
			call := func(slots map[time.Time]chartapi.Status, fill chartapi.FillState) chartAnnotationsOut {
				out, _ := callAnnotations(t, predServer(t, Options{Predictions: &memStore{}, Chart: slotAPI{status: slots, fill: fill}}), args)
				return out
			}
			missing := map[time.Time]chartapi.Status{c.slot(margin): chartapi.StatusNotCollected}

			failed := call(missing, chartapi.FillTimeout)
			ok := call(missing, chartapi.FillOK)
			if failed.DataNote != annotationMarginNote || ok.DataNote != "" {
				t.Fatalf("notes %q and %q; want the margin note with a failed fill and none with a successful one", failed.DataNote, ok.DataNote)
			}
			failed.DataNote = ""
			if !reflect.DeepEqual(failed, ok) {
				t.Errorf("lists differ with a failed fill:\n%+v\nwithout the fill failure:\n%+v", failed, ok)
			}

			// A failed fill with every margin bar whole is no note.
			if whole := call(nil, chartapi.FillTimeout); whole.DataNote != "" {
				t.Errorf("failed fill with no incomplete margin bar: note %q", whole.DataNote)
			}
		})
	}
}
