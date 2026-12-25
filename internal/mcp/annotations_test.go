package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
)

// walkPrices is a reproducible price walk, one [open high low close] per bar.
func walkPrices(seed int64, n int, frac string) [][4]string {
	r := rand.New(rand.NewSource(seed))
	price := 1000
	out := make([][4]string, n)
	for i := range out {
		o := price
		c := o + r.Intn(9) - 4
		h, l := max(o, c)+r.Intn(3), min(o, c)-r.Intn(3)
		if r.Intn(10) == 0 {
			c, h = o+10, o+12
		}
		price = c
		out[i] = [4]string{strconv.Itoa(o) + frac, strconv.Itoa(h) + frac, strconv.Itoa(l) + frac, strconv.Itoa(c) + frac}
	}
	return out
}

func annotationsNow(t *testing.T, at time.Time) {
	t.Helper()
	nowFunc = func() time.Time { return at }
	t.Cleanup(func() { nowFunc = time.Now })
}

func callAnnotations(t *testing.T, s *retroServer, args map[string]any) (chartAnnotationsOut, []byte) {
	t.Helper()
	tr := s.call(t, "chart_annotations", args)
	if tr.IsError {
		t.Fatalf("tool error: %s", tr.text())
	}
	var out chartAnnotationsOut
	if err := json.Unmarshal(tr.StructuredContent, &out); err != nil {
		t.Fatal(err)
	}
	return out, tr.StructuredContent
}

func klinesServer(t *testing.T, tf string, start time.Time, step time.Duration, rows [][4]string) *retroServer {
	t.Helper()
	return predServer(t, Options{Predictions: &memStore{}, Klines: &structureKlines{
		ignoreCutoff: true,
		rows:         map[string][]binancepublic.Kline{tf: klinesOf(start, step, rows...)},
	}})
}

func TestChartAnnotationsNeverLooksAhead(t *testing.T) {
	const frac = ".123456789012345678"
	start := structStart
	rows := walkPrices(3, 150, frac)
	cutoff := start.Add(150 * time.Hour)
	annotationsNow(t, start.Add(30*24*time.Hour))
	args := map[string]any{"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339), "limit": 50}

	// The appended bars hold a spike and its two right-hand bars, so they
	// confirm pivots the bars up to the cutoff do not.
	n := func(v int) string { return strconv.Itoa(v) + frac }
	low := [4]string{n(1), n(2), n(1), n(1)}
	later := [][4]string{{n(1000), n(5000), n(900), n(1000)}, low, low, low}
	base, baseJSON := callAnnotations(t, klinesServer(t, "1h", start, time.Hour, rows), args)
	all := append(slices.Clone(rows), later...)
	_, allJSON := callAnnotations(t, klinesServer(t, "1h", start, time.Hour, all), args)
	if !bytes.Equal(baseJSON, allJSON) {
		t.Fatalf("bars after the cutoff changed the output:\n%s\n%s", baseJSON, allJSON)
	}
	args["cutoff"] = start.Add(154 * time.Hour).Format(time.RFC3339)
	wider, _ := callAnnotations(t, klinesServer(t, "1h", start, time.Hour, all), args)
	if !slices.ContainsFunc(wider.Pivots, func(p board.AnnotationPivot) bool { return p.ConfirmedAt.UTC.After(cutoff) }) {
		t.Fatal("the appended bars confirm no further pivot, so the comparison proves nothing")
	}
	if len(base.Pivots) == 0 || base.BarsUsed != 150 {
		t.Fatalf("base = %d pivots over %d bars", len(base.Pivots), base.BarsUsed)
	}
	for _, p := range base.Pivots {
		if p.ConfirmedAt == nil || p.ConfirmedAt.UTC.After(cutoff) || p.State != "confirmed" {
			t.Errorf("pivot %+v", p)
		}
		if !strings.HasSuffix(p.Price, frac) {
			t.Errorf("pivot price %s lost digits", p.Price)
		}
	}
	if len(base.OrderBlocks) == 0 || !strings.HasSuffix(base.OrderBlocks[0].Top, frac) {
		t.Errorf("order block prices lost digits: %+v", base.OrderBlocks)
	}
	if !strings.Contains(base.Note, "operator-drawn lines") {
		t.Errorf("note = %q", base.Note)
	}
}

func TestChartAnnotationsLimitsNewestFirst(t *testing.T) {
	cutoff := structStart.Add(330 * time.Hour)
	annotationsNow(t, cutoff)
	s := klinesServer(t, "1h", structStart, time.Hour, walkPrices(3, 330, ""))
	args := map[string]any{"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339), "limit": 50}
	wide, _ := callAnnotations(t, s, args)
	args["limit"] = 1
	one, _ := callAnnotations(t, s, args)
	delete(args, "limit")
	def, _ := callAnnotations(t, s, args)
	if wide.PivotsTotal < 21 || len(def.Pivots) != 20 || len(one.Pivots) != 1 || one.PivotsTotal != wide.PivotsTotal {
		t.Fatalf("pivots: total %d, default %d, one %d", wide.PivotsTotal, len(def.Pivots), len(one.Pivots))
	}
	for i := 1; i < len(wide.Pivots); i++ {
		if wide.Pivots[i].BarTime.UTC.After(wide.Pivots[i-1].BarTime.UTC) {
			t.Fatalf("pivots are not newest first at %d", i)
		}
	}
	if !one.Pivots[0].BarTime.UTC.Equal(wide.Pivots[0].BarTime.UTC) {
		t.Fatalf("limit 1 kept %+v", one.Pivots[0])
	}
}

func TestChartAnnotationsWindowBinance(t *testing.T) {
	// 4h: the board shows the newest 84 closed bars.
	const step = 4 * time.Hour
	cutoff := structStart.Add(100 * step)
	annotationsNow(t, cutoff)
	args := map[string]any{"symbol": "BINANCE:BTCUSDT", "tf": "4h", "cutoff": cutoff.Format(time.RFC3339), "limit": 50}
	rows := walkPrices(5, 100, "")
	full, fullJSON := callAnnotations(t, klinesServer(t, "4h", structStart, step, rows), args)
	changed := slices.Clone(rows)
	for i := range 16 {
		changed[i] = [4]string{"5", "90000", "1", "7"}
	}
	_, changedJSON := callAnnotations(t, klinesServer(t, "4h", structStart, step, changed), args)
	if full.BarsUsed != 84 || !full.FirstBarTime.UTC.Equal(structStart.Add(16*step)) || !bytes.Equal(fullJSON, changedJSON) {
		t.Fatalf("bars %d from %v:\n%s\n%s", full.BarsUsed, full.FirstBarTime, fullJSON, changedJSON)
	}
}

// The 15m window is wider than one klines page.
func TestChartAnnotationsReadsBinancePastOnePage(t *testing.T) {
	const step = 15 * time.Minute
	cutoff := structStart.Add(1400 * step)
	annotationsNow(t, cutoff)
	fake := &structureKlines{rows: map[string][]binancepublic.Kline{"15m": klinesOf(structStart, step, walkPrices(5, 1400, "")...)}}
	s := predServer(t, Options{Predictions: &memStore{}, Klines: pageKlines{fake, t}})
	out, _ := callAnnotations(t, s, map[string]any{"symbol": "BINANCE:BTCUSDT", "tf": "15m", "cutoff": cutoff.Format(time.RFC3339)})
	if out.BarsUsed != 1344 || !out.FirstBarTime.UTC.Equal(structStart.Add(56*step)) || !out.LastBarTime.UTC.Equal(cutoff.Add(-step)) {
		t.Fatalf("bars %d from %v to %v", out.BarsUsed, out.FirstBarTime, out.LastBarTime)
	}
}

// pageKlines refuses a page wider than the public reader does.
type pageKlines struct {
	next KlineReader
	t    *testing.T
}

func (p pageKlines) ClosedUntil(ctx context.Context, symbol, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	if count < 1 || count > binancepublic.MaxCount {
		p.t.Errorf("page of %d klines", count)
		return nil, binancepublic.ErrUnavailable
	}
	return p.next.ClosedUntil(ctx, symbol, tf, cutoff, count)
}

// upbitBars answers AT reads with a walk whose first bar opens at start, and
// with a missing row for every slot in gaps.
func upbitBars(start time.Time, rows [][4]string, gaps func(time.Time) bool) *fakeRetro {
	return &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		var out []map[string]any
		for i, r := range rows {
			at := start.Add(time.Duration(i) * time.Hour)
			row := upbitRow(at, r[3], gaps != nil && gaps(at))
			row["open_price"], row["high_price"], row["low_price"] = r[0], r[1], r[2]
			if gaps != nil && gaps(at) {
				row["open_price"] = nil
			}
			out = append(out, row)
		}
		return page(out...)
	}}
}

func TestChartAnnotationsWindowUpbit(t *testing.T) {
	// The 1h window ending 2026-03-20 opens 13 KST days earlier at 00:00.
	cutoff := time.Date(2026, 3, 20, 3, 0, 0, 0, time.UTC)
	from := time.Date(2026, 3, 6, 15, 0, 0, 0, time.UTC)
	annotationsNow(t, cutoff)
	start := from.Add(-48 * time.Hour)
	rows := walkPrices(5, int(cutoff.Sub(start)/time.Hour), "")
	args := map[string]any{"symbol": "UPBIT:BTCKRW", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339), "limit": 50}

	full, fullJSON := callAnnotations(t, predServer(t, Options{Predictions: &memStore{}, Retro: upbitBars(start, rows, nil)}), args)
	changed := slices.Clone(rows)
	for i := range 46 {
		changed[i] = [4]string{"5", "90000", "1", "7"}
	}
	// Changed and missing bars before the two-hour margin neither change the
	// output nor refuse the read.
	old := func(at time.Time) bool { return at.Before(from.Add(-2*time.Hour)) && at.Hour()%5 == 0 }
	_, changedJSON := callAnnotations(t, predServer(t, Options{Predictions: &memStore{}, Retro: upbitBars(start, changed, old)}), args)
	if full.BarsUsed != int(cutoff.Sub(from)/time.Hour) || !full.FirstBarTime.UTC.Equal(from) || !bytes.Equal(fullJSON, changedJSON) {
		t.Fatalf("bars %d from %v:\n%s\n%s", full.BarsUsed, full.FirstBarTime, fullJSON, changedJSON)
	}
	missing := func(at time.Time) bool { return at.Equal(from.Add(30 * time.Hour)) }
	tr := predServer(t, Options{Predictions: &memStore{}, Retro: upbitBars(start, rows, missing)}).call(t, "chart_annotations", args)
	if !tr.IsError || !strings.HasPrefix(tr.text(), codeIncompleteHistory+" · ") {
		t.Fatalf("a missing bar inside the window: %s", tr.text())
	}
}

// krHours is KRX regular-session 1h bars: seven a day, the last half an hour
// long and closing the session.
func krHours(days []time.Time, seed int64) []chartseries.Bar {
	prices := walkPrices(seed, len(days)*7, "")
	var out []chartseries.Bar
	for d, open := range days {
		for hour := range 7 {
			p := prices[d*7+hour]
			at := open.Add(time.Duration(hour) * time.Hour)
			end := at.Add(time.Hour)
			if hour == 6 {
				end = at.Add(30 * time.Minute)
			}
			out = append(out, chartseries.Bar{
				Row: chartseries.Row{At: at, Venue: "KRX", Segment: "KRX_REGULAR", Open: p[0], High: p[1], Low: p[2], Close: p[3], Volume: "10"},
				End: end, Complete: true, EndsSeries: hour == 6,
			})
		}
	}
	return out
}

func krServer(t *testing.T, bars []chartseries.Bar) *retroServer {
	t.Helper()
	stored := storedChartFunc(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		var out []chartseries.Bar
		for _, b := range bars {
			if !b.At.Before(q.From) && b.At.Before(q.Until) {
				out = append(out, b)
			}
		}
		return chartseries.Result{Bars: out}, nil
	})
	return predServer(t, Options{Predictions: &memStore{}, StoredChart: stored})
}

func krDays(month time.Month, days ...int) []time.Time {
	out := make([]time.Time, len(days))
	for i, d := range days {
		out[i] = time.Date(2026, month, d, 0, 0, 0, 0, time.UTC)
	}
	return out
}

func TestChartAnnotationsKRSessions(t *testing.T) {
	bars := krHours(krDays(11, 2, 3, 4, 5, 6, 9, 10, 11, 12, 13), 2)
	cutoff := bars[len(bars)-1].End
	annotationsNow(t, cutoff)
	s := krServer(t, bars)
	args := map[string]any{"symbol": "KRX:005930", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339), "limit": 50}
	got, _ := callAnnotations(t, s, args)

	// The stored reader's session-end flag travels beside each bar.
	stored := storedChartFunc(func(context.Context, chartseries.Request) (chartseries.Result, error) {
		return chartseries.Result{Bars: bars}, nil
	})
	sym, err := parseChartUntilSymbol("KRX:005930")
	if err != nil {
		t.Fatal(err)
	}
	read, _, err := storedBarsUntil(context.Background(), stored, sym, "kr", "KRX", "1h", time.Time{}, cutoff, len(bars))
	if err != nil || len(read) != len(bars) {
		t.Fatalf("read %d bars: %v", len(read), err)
	}
	for i := range read {
		if read[i].endsSeries != bars[i].EndsSeries {
			t.Fatalf("bar %d ends series = %v", i, read[i].endsSeries)
		}
	}

	// The tool hands the board function the reader's own rows, session ends
	// included; internal/board tests that function against the board path.
	want := board.ChartAnnotations("kr", "005930", "1h", cutoff, bars)
	marshal := func(v ...any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got.BarsUsed != len(bars) || marshal(got.Pivots, got.OrderBlocks, got.FairValueGaps, got.Patterns, got.FalseBreakouts, got.Channel) !=
		marshal(firstN(want.Pivots, 50), firstN(want.OrderBlocks, 50), firstN(want.FairValueGaps, 50), firstN(want.Patterns, 50),
			firstN(want.FalseBreakouts, 50), want.Channel) {
		t.Fatalf("bars %d; tool %s", got.BarsUsed, marshal(got))
	}
	if got.PivotsTotal == 0 || got.FairValueGapsTotal == 0 {
		t.Fatalf("nothing to compare: %s", marshal(got))
	}

	// chart_bars_until keeps the JSON it has on main (3399700) for this fixture.
	tr := s.call(t, "chart_bars_until", map[string]any{"symbol": "KRX:005930", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339), "count": 100})
	if tr.IsError {
		t.Fatal(tr.text())
	}
	if sum := fmt.Sprintf("%x", sha256.Sum256(tr.StructuredContent)); sum != krBarsUntilOnMain {
		t.Fatalf("chart_bars_until JSON hash = %s", sum)
	}
}

func TestChartAnnotationsWindowKR(t *testing.T) {
	// The 1h window ending 2026-11-13 opens on 2026-10-31 KST.
	inside := krDays(11, 2, 3, 4, 5, 6, 9, 10, 11, 12, 13)
	before := krDays(10, 28, 29, 30)
	recent := krHours(inside, 2)
	cutoff := recent[len(recent)-1].End
	annotationsNow(t, cutoff)
	args := map[string]any{"symbol": "KRX:005930", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339), "limit": 50}
	alone, aloneJSON := callAnnotations(t, krServer(t, recent), args)
	old := krHours(before, 9)
	for i := range old {
		old[i].High, old[i].Complete = "90000", i%3 != 0
	}
	_, withOldJSON := callAnnotations(t, krServer(t, append(old, recent...)), args)
	if alone.BarsUsed != len(recent) || !bytes.Equal(aloneJSON, withOldJSON) {
		t.Fatalf("older bars changed the output:\n%s\n%s", aloneJSON, withOldJSON)
	}
	gap := slices.Delete(slices.Clone(recent), 10, 11)
	tr := krServer(t, gap).call(t, "chart_annotations", args)
	if !tr.IsError || !strings.HasPrefix(tr.text(), codeIncompleteHistory+" · ") {
		t.Fatalf("a missing session bar: %s", tr.text())
	}
	partial := slices.Clone(recent)
	partial[10].Complete = false
	tr = krServer(t, partial).call(t, "chart_annotations", args)
	if !tr.IsError || !strings.HasPrefix(tr.text(), codeIncompleteHistory+" · ") {
		t.Fatalf("a skipped bar: %s", tr.text())
	}
}

func TestChartAnnotationsRefusalsAndSealedWindow(t *testing.T) {
	cutoff := structStart.Add(150 * time.Hour)
	annotationsNow(t, cutoff)
	s := klinesServer(t, "1h", structStart, time.Hour, walkPrices(3, 150, ""))
	args := func(over map[string]any) map[string]any {
		out := map[string]any{"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339)}
		for k, v := range over {
			out[k] = v
		}
		return out
	}
	for name, tc := range map[string]struct {
		code string
		over map[string]any
	}{
		"future cutoff":      {codeInvalidArgument, map[string]any{"cutoff": cutoff.Add(time.Second).Format(time.RFC3339)}},
		"bad cutoff":         {codeInvalidArgument, map[string]any{"cutoff": "today"}},
		"unsupported symbol": {codeUnsupportedSymbol, map[string]any{"symbol": "KRAKEN:BTCUSD"}},
		"limit 0":            {codeInvalidArgument, map[string]any{"limit": 0}},
		"limit 51":           {codeInvalidArgument, map[string]any{"limit": 51}},
	} {
		tr := s.call(t, "chart_annotations", args(tc.over))
		if !tr.IsError || !strings.HasPrefix(tr.text(), tc.code+" · ") {
			t.Errorf("%s: %s", name, tr.text())
		}
		// The sibling answers a bad symbol and cutoff with the same code.
		if _, hasLimit := tc.over["limit"]; !hasLimit {
			sibling := s.call(t, "chart_structure_until", args(tc.over))
			if !sibling.IsError || !strings.HasPrefix(sibling.text(), tc.code+" · ") {
				t.Errorf("chart_structure_until %s: %s", name, sibling.text())
			}
		}
	}

	out, _ := callAnnotations(t, s, args(nil))
	if out.SealedWindow || out.SealedWindowNote != "" {
		t.Errorf("an open date is marked sealed: %q", out.SealedWindowNote)
	}
	sealedCutoff := sealedFrom.Add(150 * time.Hour)
	annotationsNow(t, sealedCutoff)
	sealedServer := klinesServer(t, "1h", sealedFrom, time.Hour, walkPrices(3, 150, ""))
	got, _ := callAnnotations(t, sealedServer, args(map[string]any{"cutoff": sealedCutoff.Format(time.RFC3339)}))
	if !got.SealedWindow || got.SealedWindowNote != sealedDateNote {
		t.Errorf("sealed window = %v %q", got.SealedWindow, got.SealedWindowNote)
	}
}

func TestChartAnnotationsIsListedReadOnlyWithAPredictionStore(t *testing.T) {
	cutoff := structStart.Add(150 * time.Hour)
	annotationsNow(t, cutoff)
	klines := &structureKlines{rows: map[string][]binancepublic.Kline{"1h": klinesOf(structStart, time.Hour, walkPrices(3, 150, "")...)}}
	for _, stored := range []bool{true, false} {
		opts := Options{Profile: "retro", Quiz: &comparisonQuizFixture{}, Chart: structureChartSource{}, Klines: klines}
		if stored {
			opts.Predictions = &memStore{}
		}
		h, err := NewHandler(opts)
		if err != nil {
			t.Fatal(err)
		}
		for _, writer := range []string{"", "writer-a"} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.ServeHTTP(w, r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{QuizWriter: writer})))
			}))
			t.Cleanup(srv.Close)
			s := &retroServer{mcp: srv, logs: &bytes.Buffer{}}
			result, rpcErr := s.rpc(t, "tools/list", map[string]any{})
			if rpcErr != nil {
				t.Fatalf("tools/list: %s", rpcErr)
			}
			var list struct {
				Tools []struct {
					Name        string `json:"name"`
					Annotations struct {
						ReadOnlyHint bool `json:"readOnlyHint"`
					} `json:"annotations"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(result, &list); err != nil {
				t.Fatal(err)
			}
			listed, readOnly := false, false
			for _, tool := range list.Tools {
				if tool.Name == "chart_annotations" {
					listed, readOnly = true, tool.Annotations.ReadOnlyHint
				}
			}
			if listed != stored || readOnly != stored {
				t.Errorf("store %v writer %q: listed %v read-only %v", stored, writer, listed, readOnly)
			}
			if stored && writer != "" {
				// The chart API fixture serves Upbit and Binance flat bars.
				tr := s.call(t, "chart_annotations", map[string]any{
					"symbol": "BINANCE:BTCUSDT", "tf": "1d", "cutoff": cutoff.Format(time.RFC3339),
				})
				if tr.IsError {
					t.Errorf("writer call: %s", tr.text())
				}
			}
		}
	}
}

const krBarsUntilOnMain = "e4576dc5901a7f25ad58196eccb0c2d8eba719f3988a6439a30bce2cddef9d25"
