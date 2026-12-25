package board

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

// directSource is a direct series whose read came to fill, with the slots of
// [from, until) incomplete.
func directSource(step time.Duration, fill chartapi.FillState, from, until time.Time) *layerSource {
	src := newLayerSource(11, step, quizCutoff)
	src.fill = fill
	for at := from; at.Before(until); at = at.Add(step) {
		src.status[at] = chartapi.StatusIncomplete
	}
	return src
}

// The direct series reads a failed fill as incomplete bars, which prove neither
// a new listing nor a slot that is not stored (hk 10762).
func TestQuizLayersReadAFailedDirectFillAsUnread(t *testing.T) {
	first := layerFirstSlot("upbit", "1h")
	window := time.Date(2026, 5, 6, 15, 0, 0, 0, time.UTC)
	before := func(n int) time.Time { return quizCutoff.Add(-time.Duration(n) * time.Hour) }
	layers := func(src *layerSource, from time.Time) string {
		return layersOfRows(t, "1h", src.rows(from, quizCutoff, true))
	}
	listed := directSource(time.Hour, "", first, before(100))
	margin := directSource(time.Hour, "", first, window)
	for _, c := range []struct {
		name        string
		from, until time.Time
		ok, timeout string
	}{
		{"older than 100 hours", first, before(100), layers(listed, before(100)), layerNoLayers("unread")},
		{"every slot", first, quizCutoff, layerNoLayers("no_bars"), layerNoLayers("unread")},
		{"the margin alone", first, window, layers(margin, window), layers(margin, window)},
		{"the window's first bar", window, window.Add(time.Hour), layerNoLayers("missing_bars"), layerNoLayers("unread")},
		{"a bar inside the window", before(50), before(49), layerNoLayers("missing_bars"), layerNoLayers("unread")},
		{"no slot", first, first, layers(newLayerSource(11, time.Hour, quizCutoff), first), layers(newLayerSource(11, time.Hour, quizCutoff), first)},
	} {
		t.Run(c.name, func(t *testing.T) {
			for fill, want := range map[chartapi.FillState]string{chartapi.FillOK: c.ok, chartapi.FillTimeout: c.timeout} {
				if got := layerGet(t, quizAllKinds(), directSource(time.Hour, fill, c.from, c.until), ""); got != want {
					t.Errorf("fill %s: %s, want %s", fill, got, want)
				}
			}
		})
	}

	// A trade-free slot of a failed read is still proven trade-free.
	quiet := directSource(time.Hour, chartapi.FillTimeout, first, first)
	quiet.status[before(30)] = chartapi.StatusNoTrade
	if got := layerGet(t, quizAllKinds(), quiet, ""); got != layers(quiet, first) {
		t.Errorf("a trade-free slot: %s", got)
	}

	// Binance 4h is direct too; a 15m series is folded from minutes and keeps
	// what an incomplete bar means.
	if got := layerGet(t, layerQuestion("BINANCE:BTCUSDT", "1h"),
		directSource(time.Hour, chartapi.FillRateLimited, before(50), before(49)), ""); got != layerNoLayers("unread") {
		t.Errorf("binance: %s", got)
	}
	minutes := directSource(15*time.Minute, chartapi.FillTimeout, quizCutoff.Add(-time.Hour), quizCutoff)
	if got := layerGet(t, layerQuestion("UPBIT:BTCKRW", "15m"), minutes, ""); got != layerNoLayers("missing_bars") {
		t.Errorf("15m: %s", got)
	}
}

// The chart shares the layers' reader and answers a failed direct fill as it
// did before the layers read it as unread: the digests are of main's answers.
func TestQuizChartOfAFailedDirectFillIsUnchanged(t *testing.T) {
	for _, c := range []struct {
		name string
		fill bool
		want string
	}{
		{"stored", false, "b674b6289fcad9e923afbbc940ff4713c5e47bcb3100a9ed2ce6f3246c59b9cf"},
		{"fill", true, "be7e20d7d7ebe64178f4b06c4e0762418fc570e82d848d288704562f113e44b1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := directSource(time.Hour, chartapi.FillTimeout, layerFirstSlot("upbit", "1h"), quizCutoff.Add(-100*time.Hour))
			reply := (server{quizBars: src}).quizChartFor(context.Background(), quizAllKinds().View(), quizUntil, c.fill)
			body, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(body)
			if got := hex.EncodeToString(sum[:]); got != c.want {
				t.Errorf("chart = %s: %.600s", got, body)
			}
		})
	}
}
