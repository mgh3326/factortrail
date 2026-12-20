package board

import (
	"context"
	"html"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

type practiceHTFSource struct {
	requests  []chartseries.Request
	lowerFrom time.Time
}

func (s *practiceHTFSource) ReadChart(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
	s.requests = append(s.requests, q)
	var bars []chartseries.Bar
	step := chartStep(q.TF)
	for offset := time.Duration(0); offset < 20*time.Hour; offset += step {
		at := practiceBase.Add(offset)
		if q.TF != "4h" && at.Before(s.lowerFrom) {
			continue
		}
		prices := [4]string{"107", "121", "95", "116"}
		if q.TF == "4h" {
			prices = [][4]string{
				{"100", "102", "95", "97"},
				{"97", "112", "96", "110"},
				{"111", "120", "110", "118"},
				{"118", "121", "105", "115"},
				{"115", "121", "90", "117"},
			}[int(offset/step)]
		}
		// Deliberately include bars after q.AsOf, including a bar that
		// opened before the replay cursor and closes after it.
		bars = append(bars, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: "upbit", Open: prices[0], High: prices[1], Low: prices[2], Close: prices[3]},
			End: at.Add(step), Complete: true,
		})
	}
	return chartseries.Result{Source: chartseries.Database, Bars: bars}, nil
}

func TestPracticeHTFReplay(t *testing.T) {
	for _, tf := range []string{"1h", "15m"} {
		t.Run(tf, func(t *testing.T) {
			source := &practiceHTFSource{}
			nowFunc = func() time.Time { return practiceBase.Add(20 * time.Hour) }
			t.Cleanup(func() { nowFunc = time.Now })
			h, err := New(&fixture{}, WithChart(source))
			if err != nil {
				t.Fatal(err)
			}
			h = withOperator(h, "op@example.com")
			step := chartStep(tf)
			formed := practiceBase.Add(12 * time.Hour)
			before := practiceURL("upbit", "KRW-BTC", tf, strconv.FormatInt(formed.Add(-2*step).Unix(), 10), 0)
			render := func(link string) string {
				t.Helper()
				return request(t, h, http.MethodGet, link, false, http.StatusOK)
			}

			off := render(before)
			options := regexp.MustCompile(`(?s)<select name="htf">(.*?)</select>`).FindStringSubmatch(off)
			if len(options) != 2 || !strings.Contains(options[1], `<option value="4h" selected>`) {
				t.Fatalf("4h default missing: %v", options)
			}
			var offered []string
			for _, option := range regexp.MustCompile(`<option value="([^"]+)"`).FindAllStringSubmatch(options[1], -1) {
				offered = append(offered, option[1])
			}
			want := []string{"4h", "12h", "1d"}
			if tf == "15m" {
				want = append([]string{"1h"}, want...)
			}
			if !slices.Equal(offered, want) || chartJSON(t, off).HTF != nil {
				t.Fatalf("options=%v, expected %v and overlay off", offered, want)
			}
			for _, q := range source.requests {
				if q.TF != tf {
					t.Fatalf("off read %s", q.TF)
				}
			}

			page := render(before + "&htf_boxes=1")
			early := chartJSON(t, page).HTF
			if early == nil || len(early.FVG) != 0 || len(early.OB) != 1 {
				t.Fatalf("before formation: %+v", early)
			}
			if early.OB[0].T != practiceBase.Add(8*time.Hour).Unix() || early.OB[0].ToT != formed.Add(-step).Unix() {
				t.Fatalf("early OB coordinates: %+v", early.OB[0])
			}
			cutoff := formed.Add(-step)
			if !slices.ContainsFunc(source.requests, func(q chartseries.Request) bool {
				return q.TF == "4h" && q.AsOf.Equal(cutoff)
			}) {
				t.Fatalf("no 4h source read as of %s", cutoff)
			}
			next := regexp.MustCompile(`class="chart-practice-next" href="([^"]+)"`).FindStringSubmatch(page)
			if len(next) != 2 {
				t.Fatal("next-bar link missing")
			}
			d := chartJSON(t, render(html.UnescapeString(next[1])))
			if d.TF != tf || d.HTF == nil || d.HTF.TF != "4h" || len(d.HTF.FVG) != 1 {
				t.Fatalf("at formation: chart=%s overlay=%+v", d.TF, d.HTF)
			}
			gap := d.HTF.FVG[0]
			if gap.T != formed.Unix() || gap.ToT != formed.Unix() || gap.Rule != fvgRule ||
				gap.TopY != 110 || gap.BottomY != 102 || gap.State != "untouched" {
				t.Fatalf("new gap: %+v", gap)
			}

			touchClose := practiceBase.Add(16 * time.Hour)
			for _, at := range []time.Time{touchClose.Add(-step), touchClose} {
				link := practiceURL("upbit", "KRW-BTC", tf, strconv.FormatInt(at.Add(-step).Unix(), 10), 0)
				overlay := chartJSON(t, render(link+"&htf=4h&htf_boxes=1")).HTF
				native := chartJSON(t, render(practiceWindowURL("upbit", "KRW-BTC", "4h", "", 0, at)))
				if overlay == nil || len(overlay.FVG) == 0 || len(native.FVG) == 0 {
					t.Fatalf("missing gap at %s", at)
				}
				got, expected := overlay.FVG[0], native.FVG[0]
				wantState := "untouched"
				if at.Equal(touchClose) {
					wantState = "touched_mid"
				}
				if got.State != expected.State || got.State != wantState || got.First["touched_mid"] != expected.First["touched_mid"] {
					t.Fatalf("gap at %s: overlay=%+v native=%+v want=%s", at, got, expected, wantState)
				}
			}

			source.lowerFrom = practiceBase.Add(17 * time.Hour)
			end := practiceBase.Add(20 * time.Hour)
			link := practiceWindowURL("upbit", "KRW-BTC", tf, "", 0, end) + "&htf_boxes=1"
			clipped := chartJSON(t, render(link)).HTF
			if clipped == nil || len(clipped.OB) != 0 || len(clipped.FVG) == 0 ||
				clipped.FVG[0].T != source.lowerFrom.Unix() || clipped.FVG[0].ToT != end.Unix() {
				t.Fatalf("expected the ended OB omitted and the overlapping FVG clipped: %+v", clipped)
			}
		})
	}
}
