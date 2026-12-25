package board

import (
	"context"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

// walkRows is a reproducible upbit 1h series with pivots, boxes, gaps,
// patterns, channels and false breakouts. frac is appended to every price.
func walkRows(seed int64, n int, frac string) []chartseries.Bar {
	bars := randomWalk(seed, n)
	rows := make([]chartseries.Bar, n)
	for i, b := range bars {
		rows[i] = chartseries.Bar{
			Row: chartseries.Row{At: b.At, Venue: "upbit", Open: b.OpenS + frac, High: b.HighS + frac,
				Low: b.LowS + frac, Close: b.CloseS + frac, Volume: strconv.Itoa(1 + i%7)},
			End: b.End, Complete: true,
		}
	}
	return rows
}

// sessionRows is two weeks of KRX regular-session 1h bars: seven a day, the
// last one half an hour long and closing the session.
func sessionRows(seed int64) []chartseries.Bar {
	r := rand.New(rand.NewSource(seed))
	price := 10000
	var rows []chartseries.Bar
	for _, day := range []int{2, 3, 4, 5, 6, 9, 10, 11, 12, 13} {
		open := time.Date(2026, 11, day, 0, 0, 0, 0, time.UTC) // 09:00 KST
		for hour := range 7 {
			at := open.Add(time.Duration(hour) * time.Hour)
			end := at.Add(time.Hour)
			if hour == 6 {
				end = at.Add(30 * time.Minute)
			}
			o := price
			c := o + r.Intn(201) - 100
			high, low := max(o, c)+r.Intn(60), min(o, c)-r.Intn(60)
			price = c
			rows = append(rows, chartseries.Bar{
				Row: chartseries.Row{At: at, Venue: "KRX", Segment: "KRX_REGULAR", Open: strconv.Itoa(o),
					High: strconv.Itoa(high), Low: strconv.Itoa(low), Close: strconv.Itoa(c), Volume: "10"},
				End: end, Complete: true, EndsSeries: hour == 6,
			})
		}
	}
	return rows
}

// boardChart is the live chart's own path over rows: marketBars reads and
// detects, buildChartData draws and detectFakeouts tests every bar.
func boardChart(t *testing.T, market, symbol, tf string, cutoff time.Time, rows []chartseries.Bar) (*chartData, []fakeoutCandidate) {
	t.Helper()
	s := server{chart: practiceChartSource(rows)}
	v := &chartView{Market: market, Symbol: symbol, TF: tf}
	from, until := chartDateWindow(cutoff, 14)
	in, _, ok := s.marketBars(context.Background(), v, market, symbol, tf, from, until, cutoff, false)
	if !ok {
		t.Fatal(v.Err)
	}
	in.step, in.tf, in.now = chartMarketStep(market, tf), tf, cutoff
	buildChartData(v, in)
	if v.Data == nil {
		t.Fatal(v.Notes)
	}
	return v.Data, detectFakeouts(v.Data, in, 0)
}

type annotationKinds struct{ pivots, blocks, gaps, patterns, necklines, channels, fakeouts int }

func assertMatchesChart(t *testing.T, got Annotations, d *chartData, candidates []fakeoutCandidate, seen *annotationKinds) {
	t.Helper()
	show := func(price string) string { return displayNumber(price, d.Currency, displayPrice) }
	number := func(price string) float64 {
		n, err := strconv.ParseFloat(price, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	var pivots []jPivot
	for _, p := range d.Pivots {
		if !p.Provisional {
			pivots = append(pivots, p)
		}
	}
	slices.Reverse(pivots)
	if len(got.Pivots) != len(pivots) {
		t.Fatalf("pivots %d, chart %d", len(got.Pivots), len(pivots))
	}
	for i, p := range pivots {
		g := got.Pivots[i]
		if g.Kind != p.Kind || g.Scale != p.Scale || g.Price != p.P || g.BarTime.UTC.Unix() != p.T || g.ClosedBeyond != p.Dim ||
			!g.ConfirmedAt.UTC.Equal(p.confirmedAt) || g.State != "confirmed" || g.Rule != "pivot-v1" {
			t.Fatalf("pivot %d = %+v, chart %+v", i, g, p)
		}
	}
	seen.pivots += len(pivots)

	if len(got.OrderBlocks) != len(d.OB) || len(got.FairValueGaps) != len(d.FVG) || len(got.Patterns) != len(d.Patterns) {
		t.Fatalf("blocks %d/%d, gaps %d/%d, patterns %d/%d", len(got.OrderBlocks), len(d.OB),
			len(got.FairValueGaps), len(d.FVG), len(got.Patterns), len(d.Patterns))
	}
	for i, g := range got.OrderBlocks {
		k := len(d.OB) - 1 - i
		j := d.OB[k]
		if g.Rule != "ob-v1" || g.State != j.State || g.BarTime.UTC.Unix() != j.T || g.FormedAt.UTC.Unix() != j.FormedT ||
			g.Top != exactDecimal(d.obEdges[k].top) || g.Bottom != exactDecimal(d.obEdges[k].bottom) ||
			show(g.Stop) != j.Stop || len(g.Ladder) != 3 {
			t.Fatalf("block %d = %+v, chart %+v", i, g, j)
		}
	}
	seen.blocks += len(d.OB)
	for i, g := range got.FairValueGaps {
		k := len(d.FVG) - 1 - i
		j := d.FVG[k]
		if g.Rule != "fvg-v1" || g.State != j.State || g.BarTime.UTC.Unix() != j.T || g.ConfirmedAt.UTC.Unix() != j.ConfirmedT ||
			g.Top != exactDecimal(d.fvgEdges[k].top) || g.Bottom != exactDecimal(d.fvgEdges[k].bottom) ||
			show(g.Mid) != j.Mid || show(g.Stop) != j.Stop || len(g.Reached) != len(j.First) {
			t.Fatalf("gap %d = %+v, chart %+v", i, g, j)
		}
		for _, reached := range g.Reached {
			if j.First[reached.State] != reached.BarTime.UTC.Unix() {
				t.Fatalf("gap %d reached %+v, chart %v", i, reached, j.First)
			}
		}
	}
	seen.gaps += len(d.FVG)
	for i, g := range got.Patterns {
		j := d.Patterns[len(d.Patterns)-1-i]
		if g.Rule != j.Rule || g.Kind != j.Kind || g.State != j.State || g.FormedAt.UTC.Unix() != j.FormedT {
			t.Fatalf("pattern %d = %+v, chart %+v", i, g, j)
		}
		price := g.Neckline
		for _, l := range g.Levels {
			if l.Name == "break_line" {
				price = l.Price
			}
			if l.Name == "stop" && show(l.Price) != j.Stop {
				t.Fatalf("pattern %d stop %s, chart %s", i, l.Price, j.Stop)
			}
		}
		if price != "" && show(price) != j.Neck || price == "" && j.neckline != nil {
			t.Fatalf("pattern %d neck %q, chart %q", i, price, j.Neck)
		}
		if g.Neckline != "" {
			seen.necklines++
		}
		for _, a := range g.Anchors {
			want := map[string]struct {
				at int64
				y  float64
			}{"first": {j.FirstT, j.FirstY}, "middle": {j.MidT, j.MidY}, "second": {j.SecondT, j.SecondY}, "handle": {j.HandleT, j.HandleY}}[a.Role]
			if a.BarTime.UTC.Unix() != want.at || number(a.Price) != want.y {
				t.Fatalf("pattern %d anchor %+v, chart %+v", i, a, want)
			}
		}
	}
	seen.patterns += len(d.Patterns)

	if (got.Channel == nil) != (d.Chan == nil) {
		t.Fatalf("channel %+v, chart %+v", got.Channel, d.Chan)
	}
	if d.Chan != nil {
		if got.Channel.Rule != "channel-v1" || got.Channel.State != d.Chan.Validity {
			t.Fatalf("channel = %+v, chart %+v", got.Channel, d.Chan)
		}
		for _, l := range d.Chan.Lines {
			points := got.Channel.Lower
			if l.Kind == "upper" {
				points = got.Channel.Upper
			}
			if points[0].Time.UTC.Unix() != l.T1 || points[1].Time.UTC.Unix() != l.T2 ||
				number(points[0].Price) != l.Y1 || number(points[1].Price) != l.Y2 {
				t.Fatalf("channel %s = %+v, chart %+v", l.Kind, points, l)
			}
		}
		seen.channels++
	}

	n := 0
	for i := len(got.FalseBreakouts) - 1; i >= 0; i-- {
		row := got.FalseBreakouts[i]
		for _, st := range row.Structures {
			if n >= len(candidates) {
				t.Fatalf("more false breakouts than the chart's %d", len(candidates))
			}
			c := candidates[n]
			if row.Rule != "fakeout-v1" || !row.BarTime.UTC.Equal(c.At) || row.Direction != c.Direction || st.Type != c.Kind ||
				st.Name != c.Structure || st.Price != exactDecimal(c.Level) || row.Stop != exactDecimal(c.Stop) ||
				row.Close != exactDecimal(c.Close) || row.Target != exactDecimal(c.Target) || row.State != c.Outcome.Event.Key {
				t.Fatalf("false breakout %d = %+v %+v, chart %+v", n, row, st, c)
			}
			n++
		}
	}
	if n != len(candidates) {
		t.Fatalf("false breakouts %d, chart %d", n, len(candidates))
	}
	seen.fakeouts += n
}

func TestChartAnnotationsMatchTheChart(t *testing.T) {
	var seen annotationKinds
	for seed := int64(1); seed <= 3; seed++ {
		rows := walkRows(seed, 180, "")
		cutoff := rows[len(rows)-1].End
		got := ChartAnnotations("upbit", "BTCKRW", "1h", cutoff, rows)
		if got.BarsUsed != len(rows) || !got.FirstBarTime.UTC.Equal(rows[0].At) || !got.LastBarTime.UTC.Equal(rows[len(rows)-1].At) {
			t.Fatalf("seed %d: bars %d from %+v to %+v", seed, got.BarsUsed, got.FirstBarTime, got.LastBarTime)
		}
		d, candidates := boardChart(t, "upbit", "BTC", "1h", cutoff, rows)
		assertMatchesChart(t, got, d, candidates, &seen)
	}
	if seen.pivots == 0 || seen.blocks == 0 || seen.gaps == 0 || seen.patterns == 0 || seen.necklines == 0 ||
		seen.channels == 0 || seen.fakeouts == 0 {
		t.Fatalf("a kind was never compared: %+v", seen)
	}
}

// A kr 1h series crosses a session end every seventh bar.
func TestChartAnnotationsMatchTheChartAcrossSessions(t *testing.T) {
	var seen annotationKinds
	for seed := int64(1); seed <= 4; seed++ {
		rows := sessionRows(seed)
		cutoff := rows[len(rows)-1].End
		got := ChartAnnotations("kr", "005930", "1h", cutoff, rows)
		if got.BarsUsed != len(rows) {
			t.Fatalf("seed %d: bars %d", seed, got.BarsUsed)
		}
		d, candidates := boardChart(t, "kr", "005930", "1h", cutoff, rows)
		assertMatchesChart(t, got, d, candidates, &seen)
	}
	if seen.pivots == 0 || seen.blocks == 0 || seen.gaps == 0 || seen.patterns == 0 || seen.fakeouts == 0 {
		t.Fatalf("a kind was never compared: %+v", seen)
	}
}

func TestChartAnnotationsKeepExactPrices(t *testing.T) {
	const frac = ".123456789012345678"
	rows := walkRows(1, 180, frac)
	got := ChartAnnotations("upbit", "BTCKRW", "1h", rows[len(rows)-1].End, rows)
	if len(got.Pivots) == 0 || len(got.OrderBlocks) == 0 || len(got.FairValueGaps) == 0 {
		t.Fatalf("nothing to check: %+v", got)
	}
	prices := []string{got.Pivots[0].Price, got.OrderBlocks[0].Top, got.OrderBlocks[0].Bottom, got.OrderBlocks[0].Stop,
		got.FairValueGaps[0].Top, got.FairValueGaps[0].Bottom}
	for _, price := range prices {
		if !strings.HasSuffix(price, frac) {
			t.Errorf("price %s lost digits", price)
		}
		n, _ := strconv.ParseFloat(price, 64)
		if strconv.FormatFloat(n, 'f', -1, 64) == price {
			t.Errorf("a float64 holds %s, so the check proves nothing", price)
		}
	}
}

func TestAnnotationWindow(t *testing.T) {
	cutoff := time.Date(2026, 11, 20, 6, 30, 0, 0, time.UTC) // 15:30 KST
	kstDay := func(month time.Month, day int) time.Time { return time.Date(2026, month, day, 0, 0, 0, 0, kst) }
	for _, tc := range []struct {
		market, tf string
		from       time.Time
		count      int
	}{
		{"binance", "15m", time.Time{}, 1344},
		{"binance", "1h", time.Time{}, 336},
		{"binance", "4h", time.Time{}, 84},
		{"binance", "1d", time.Time{}, 180},
		{"upbit", "1h", kstDay(11, 7), 13*24 + 15},
		{"upbit", "15m", kstDay(11, 7), 13*96 + 62},
		{"upbit", "4h", kstDay(10, 12), 237},
		{"upbit", "1d", kstDay(5, 25), 179},
		{"kr", "1h", kstDay(11, 7), 13*24 + 16},
		{"us", "4h", kstDay(10, 12), 238},
	} {
		from, count := AnnotationWindow(tc.market, tc.tf, cutoff)
		if !from.Equal(tc.from) || count != tc.count {
			t.Errorf("%s %s: from %v count %d, want %v %d", tc.market, tc.tf, from, count, tc.from, tc.count)
		}
	}
}

func TestChartAnnotationsDropBarsOutsideTheWindow(t *testing.T) {
	rows := walkRows(1, 180, "")
	cutoff := rows[len(rows)-1].End
	want := ChartAnnotations("upbit", "BTCKRW", "1h", cutoff, rows)
	old := rows[0]
	old.At, old.End = old.At.AddDate(0, 0, -30), old.End.AddDate(0, 0, -30)
	old.High = "99999"
	later := rows[len(rows)-1]
	later.At, later.End = cutoff, cutoff.Add(time.Hour)
	got := ChartAnnotations("upbit", "BTCKRW", "1h", cutoff, append([]chartseries.Bar{later, old}, rows...))
	if got.BarsUsed != want.BarsUsed || !got.FirstBarTime.UTC.Equal(want.FirstBarTime.UTC) || len(got.Pivots) != len(want.Pivots) {
		t.Fatalf("bars %d from %v, want %d from %v", got.BarsUsed, got.FirstBarTime, want.BarsUsed, want.FirstBarTime)
	}
	if empty := ChartAnnotations("upbit", "BTCKRW", "1h", cutoff, nil); empty.BarsUsed != 0 || empty.Pivots == nil || empty.Channel != nil {
		t.Fatalf("no bars = %+v", empty)
	}
}
