package tradeplanscore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// tableReader serves bars from a table and counts its calls.
type tableReader struct {
	bars  map[time.Time]predictionscore.Lookup
	calls int
	asked []time.Time
}

func (r *tableReader) TargetBars(_ context.Context, _ predictionscore.Symbol, _ string, opens []time.Time) map[time.Time]predictionscore.Lookup {
	r.calls++
	r.asked = append(r.asked, opens...)
	out := map[time.Time]predictionscore.Lookup{}
	for _, o := range opens {
		if l, ok := r.bars[o]; ok {
			out[o] = l
		}
	}
	return out
}

func plan(id int64, kind, author, mode string, targets ...string) predictions.PlanRow {
	p := longPlan("touch", "none", targets...)
	p.ID, p.AuthorKind, p.Author, p.RecordMode = id, kind, author, mode
	return p
}

func winBars() map[time.Time]predictionscore.Lookup { // fills, then pays 120 (R 0.5)
	return padded(seq(hb{"112", "108", "111"}, hb{"121", "111", "120"}), hb{"121", "111", "120"})
}

func TestScoreReadsOncePerSymbolAndTimeframe(t *testing.T) {
	reader := &tableReader{bars: winBars()}
	rows := []predictions.PlanRow{plan(1, "analyst", "쉽알남", "live", "120"), plan(2, "claude", "claude", "live", "125")}
	rep := Score(context.Background(), reader, rows, afterExpiry)
	if reader.calls != 1 || len(reader.asked) != 24 {
		t.Errorf("reader calls = %d for %d bars, want one call for the 24 hourly bars of the shared window", reader.calls, len(reader.asked))
	}
	if rep.Rows[0].State != StateTargetHit || rep.Rows[0].R == nil || *rep.Rows[0].R != "0.5000" {
		t.Errorf("row 0 = %s %v", rep.Rows[0].State, rep.Rows[0].R)
	}
	if len(rep.Rows[0].Bars) != 24 {
		t.Errorf("bars kept for drawing = %d, want 24", len(rep.Rows[0].Bars))
	}
}

// walkLimited behaves like the Binance reader: it walks back at most 3000 bars
// from the newest bar it is asked for and fails every older one.
type walkLimited struct {
	bars  map[time.Time]predictionscore.Lookup
	calls int
}

func (r *walkLimited) TargetBars(_ context.Context, _ predictionscore.Symbol, _ string, opens []time.Time) map[time.Time]predictionscore.Lookup {
	r.calls++
	newest := opens[0]
	for _, o := range opens {
		if o.After(newest) {
			newest = o
		}
	}
	out := map[time.Time]predictionscore.Lookup{}
	for _, o := range opens {
		if newest.Sub(o) > 3000*time.Hour {
			out[o] = predictionscore.Lookup{Err: predictionscore.ErrCoverageUnknown}
			continue
		}
		if l, ok := r.bars[o]; ok {
			out[o] = l
		}
	}
	return out
}

// An old plan must keep its outcome when a much newer plan of the same symbol
// and timeframe is read in the same call.
func TestScoreKeepsOldPlansReadableWhenNewerOnesAccumulate(t *testing.T) {
	old := plan(1, "analyst", "쉽알남", "live", "120")
	newer := plan(2, "analyst", "쉽알남", "live", "120")
	gap := 4000 * time.Hour // far beyond one 3000 bar walk
	newer.PublishedAt, newer.ExpiresAt = old.PublishedAt.Add(gap), old.ExpiresAt.Add(gap)
	bars := winBars()
	for o, l := range winBars() {
		bars[o.Add(gap)] = l
	}
	reader := &walkLimited{bars: bars}
	rep := Score(context.Background(), reader, []predictions.PlanRow{old, newer}, afterExpiry.Add(gap))
	for i, row := range rep.Rows {
		if row.State != StateTargetHit {
			t.Errorf("plan %d = %s (%s), want target_hit: the walk limit must not reach it", i+1, row.State, row.Reason)
		}
	}
	if reader.calls != 2 {
		t.Errorf("reader calls = %d, want 2 chunks", reader.calls)
	}
}

// bySymbol serves each symbol its own bars.
type bySymbol map[string]map[time.Time]predictionscore.Lookup

func (b bySymbol) TargetBars(_ context.Context, s predictionscore.Symbol, _ string, opens []time.Time) map[time.Time]predictionscore.Lookup {
	out := map[time.Time]predictionscore.Lookup{}
	for _, o := range opens {
		if l, ok := b["BINANCE:"+s.Ticker][o]; ok {
			out[o] = l
		}
	}
	return out
}

func aggregateOf(t *testing.T, aggs []Aggregate, symbol, mode string) Aggregate {
	t.Helper()
	for _, a := range aggs {
		if a.Symbol == symbol && a.RecordMode == mode {
			return a
		}
	}
	t.Fatalf("no aggregate for %s %s in %+v", symbol, mode, aggs)
	return Aggregate{}
}

func TestAggregateRatesOfOneAuthor(t *testing.T) {
	// bar 0 fills at 110 (low 108, high 112); bar 1 reaches 121; the rest close at 120
	bars := padded(seq(hb{"112", "108", "111"}, hb{"121", "111", "120"}), hb{"121", "111", "120"})
	win := plan(1, "claude", "claude", "live", "120") // bar 1 pays 120: R +0.5
	stop := plan(2, "claude", "claude", "live", "120")
	stop.EntryLow, stop.Stop = "109.5", "109" // the fill bar's low 108 is through the stop: R -1
	never := plan(3, "claude", "claude", "live", "220")
	never.EntryLow, never.EntryHigh, never.Stop = "200", "210", "190" // never reached
	mark := plan(4, "claude", "claude", "live", "130")                // still open at expiry, marked at 120: R +0.5
	rep := Score(context.Background(), &tableReader{bars: bars}, []predictions.PlanRow{win, stop, never, mark}, afterExpiry)
	for i, want := range []string{StateTargetHit, StateStopped, StateNotTriggered, StateExpiredOpen} {
		if rep.Rows[i].State != want {
			t.Errorf("row %d = %s (%s), want %s", i, rep.Rows[i].State, rep.Rows[i].Reason, want)
		}
	}
	if len(rep.Aggregates) != 1 {
		t.Fatalf("aggregates = %d, want 1", len(rep.Aggregates))
	}
	a := rep.Aggregates[0]
	if a.Plans != 4 || a.Entered != 3 || a.NotTriggered != 1 || a.Decided != 3 || a.Wins != 2 || a.Stopped != 1 || a.TargetHit != 1 || a.ExpiredOpen != 1 {
		t.Errorf("aggregate = %+v", a)
	}
	if a.TriggeredRate == nil || *a.TriggeredRate != 0.75 || a.WinRate == nil || *a.WinRate != 0.666667 || a.AvgR == nil || *a.AvgR != "0.0000" {
		t.Errorf("rates = %v %v %v, want 0.75, 0.666667 and 0.0000", a.TriggeredRate, a.WinRate, a.AvgR)
	}
}

func TestLiveAndRetroAreNeverSummedAndAmbiguousAndUnknownCountApart(t *testing.T) {
	live, retro := plan(1, "analyst", "쉽알남", "live", "120"), plan(2, "analyst", "쉽알남", "retro", "120")
	amb, unk := plan(3, "analyst", "쉽알남", "live", "120"), plan(4, "analyst", "쉽알남", "live", "120")
	live.Symbol, retro.Symbol, amb.Symbol, unk.Symbol = "BINANCE:AAAUSDT", "BINANCE:AAAUSDT", "BINANCE:BBBUSDT", "BINANCE:CCCUSDT"
	reader := bySymbol{
		"BINANCE:AAAUSDT": winBars(),
		"BINANCE:BBBUSDT": padded(seq(hb{"125", "85", "100"}), hb{"112", "108", "111"}),
		"BINANCE:CCCUSDT": seq(hb{"150", "140", "145"}), // the other 23 bars are missing
	}
	rep := Score(context.Background(), reader, []predictions.PlanRow{live, retro, amb, unk}, afterExpiry)
	l, r := aggregateOf(t, rep.Aggregates, "BINANCE:AAAUSDT", "live"), aggregateOf(t, rep.Aggregates, "BINANCE:AAAUSDT", "retro")
	if l.Plans != 1 || l.Wins != 1 || r.Plans != 1 || r.Wins != 1 {
		t.Errorf("live %+v retro %+v: one plan each, never summed", l, r)
	}
	a, u := aggregateOf(t, rep.Aggregates, "BINANCE:BBBUSDT", "live"), aggregateOf(t, rep.Aggregates, "BINANCE:CCCUSDT", "live")
	if a.Ambiguous != 1 || a.Decided != 0 || a.Entered != 1 || a.WinRate != nil || a.AvgR != nil {
		t.Errorf("ambiguous aggregate = %+v: counted apart, no R", a)
	}
	if u.Unknown != 1 || u.Decided != 0 || u.Entered != 0 || u.TriggeredRate != nil {
		t.Errorf("unknown aggregate = %+v: neither a loss nor a settled entry", u)
	}
}

func ctx(funding, ratio string, backfilled bool) json.RawMessage {
	part := func(v map[string]any) map[string]any { return v }
	snap := map[string]any{"version": 1}
	if funding != "" {
		snap["funding_rate"] = part(map[string]any{"status": "ok", "backfilled": backfilled, "value": map[string]string{"funding_rate": funding}})
	} else {
		snap["funding_rate"] = part(map[string]any{"unavailable": "api_missing"})
	}
	snap["volume"] = part(map[string]any{"status": "ok", "value": map[string]string{"ratio": ratio}})
	raw, _ := json.Marshal(snap)
	return raw
}

func TestBucketedAggregatesComparePlansPerContextBucketInsideARecordMode(t *testing.T) {
	bars := padded(seq(hb{"112", "108", "111"}, hb{"121", "111", "120"}), hb{"121", "111", "120"})
	win := func(id int64, mode string, c json.RawMessage) predictions.PlanRow {
		p := plan(id, "claude", "claude", mode, "120")
		p.Context = c
		return p
	}
	loss := func(id int64, mode string, c json.RawMessage) predictions.PlanRow {
		p := win(id, mode, c)
		p.EntryLow, p.Stop = "109.5", "109"
		return p
	}
	rows := []predictions.PlanRow{
		win(1, "live", ctx("-0.0001", "1.4", false)),  // funding < 0, volume above average: +0.5
		loss(2, "live", ctx("-0.0003", "0.6", false)), // funding < 0, volume below: -1
		win(3, "live", ctx("0.0001", "1.2", false)),   // funding >= 0: +0.5
		win(4, "live", ctx("0.0002", "0.9", true)),    // funding first received after publication: na for a live plan
		win(5, "live", ctx("", "1.1", false)),         // funding unavailable: na
		win(6, "retro", ctx("0.0002", "0.9", true)),   // retro keeps it, labelled
	}
	rep := Score(context.Background(), &tableReader{bars: bars}, rows, afterExpiry)
	find := func(mode, dim, bucket string) Aggregate {
		for _, a := range rep.BucketAggregates {
			if a.RecordMode == mode && a.Dimension == dim && a.Bucket == bucket {
				return a
			}
		}
		t.Fatalf("no bucket aggregate %s/%s/%s in %+v", mode, dim, bucket, rep.BucketAggregates)
		return Aggregate{}
	}
	lt := find("live", "funding", "lt0")
	if lt.Plans != 2 || lt.Wins != 1 || lt.WinRate == nil || *lt.WinRate != 0.5 || lt.AvgR == nil || *lt.AvgR != "-0.2500" {
		t.Errorf("funding<0 = %+v, want 2 plans, win rate 0.5, avg R -0.2500", lt)
	}
	ge := find("live", "funding", "ge0")
	if ge.Plans != 1 || ge.WinRate == nil || *ge.WinRate != 1 || *ge.AvgR != "0.5000" {
		t.Errorf("funding>=0 = %+v", ge)
	}
	if na := find("live", "funding", "na"); na.Plans != 2 {
		t.Errorf("funding na = %+v, want the backfilled and the unavailable plan", na)
	}
	if rb := find("retro", "funding", "ge0_backfilled"); rb.Plans != 1 {
		t.Errorf("retro backfilled bucket = %+v", rb)
	}
	if v := find("live", "volume", "above_avg"); v.Plans != 3 {
		t.Errorf("volume above = %+v, want plans 1, 3 and 5", v)
	}
	if v := find("live", "volume", "below_avg"); v.Plans != 2 {
		t.Errorf("volume below = %+v, want plans 2 and 4", v)
	}
	for _, a := range rep.BucketAggregates {
		if a.RecordMode == "retro" && a.Plans != 1 {
			t.Errorf("a retro bucket %+v holds a live plan", a)
		}
	}
}

func TestFixtureReplayOfTwoBTCUSDTDailyPlans(t *testing.T) {
	raw, err := os.ReadFile("testdata/btcusdt_1d_2026-11-21_12-11.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows [][]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	bars := map[time.Time]predictionscore.Lookup{}
	for _, r := range rows {
		open := time.UnixMilli(int64(r[0].(float64))).UTC()
		bars[open] = predictionscore.Lookup{Bar: predictionscore.Bar{
			OpenAt: open, CloseAt: open.Add(24 * time.Hour), Open: r[1].(string), High: r[2].(string), Low: r[3].(string), Close: r[4].(string),
		}}
	}
	reader := &tableReader{bars: bars}
	now := time.Date(2026, 12, 12, 20, 0, 0, 0, time.UTC) // the 12-12 bar is still running
	mk := func(id int64, published time.Time, low, high, stop, rule, partial string, targets ...string) predictions.PlanRow {
		return predictions.PlanRow{
			ID: id, AuthorKind: "analyst", Author: "쉽알남", Symbol: "BINANCE:BTCUSDT", TF: "1d", Side: "long",
			PublishedAt: published, EntryLow: low, EntryHigh: high, EntryRule: rule, Stop: stop, Targets: targets,
			Partial: partial, ExpiresAt: published.Add(14 * 24 * time.Hour), RecordMode: "retro",
		}
	}
	nov26 := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	dec12 := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	plans := []predictions.PlanRow{
		// 2026-11-26, first zone (0.618-0.786 retracement): bought on 11-29 at 58,748.73, stopped out on 12-03.
		mk(1, nov26, "57157.25", "58748.73", "56000", "touch", "half_at_t1_then_stop_to_entry", "62000", "65000"),
		// second zone (1.13-1.272 extension): 12-03 trades through the zone, the stop and the first target in one bar.
		mk(2, nov26, "52553.31", "53898.49", "51000", "touch", "half_at_t1_then_stop_to_entry", "56000", "58000"),
		// the same zone with close_back: 12-03 pierces the stop before it closes back, so the plan is void.
		mk(3, nov26, "52553.31", "53898.49", "51000", "close_back", "half_at_t1_then_stop_to_entry", "56000", "58000"),
		// 2026-12-12, 0.5 retracement long at 45,678.98: no closed bar after publication yet.
		mk(4, dec12, "45678.98", "45678.98", "44000", "touch", "none", "48000", "50000"),
	}
	rep := Score(context.Background(), reader, plans, now)
	want := []struct{ state, reason, entryBar, r string }{
		{StateStopped, ReasonStopHit, "2026-11-29", "-1.0000"},
		{StateAmbiguous, ReasonSameBarStopTarget, "2026-12-03", ""},
		{StateNotTriggered, ReasonStopBeforeEntry, "", ""},
		{StatePending, ReasonWaitingForEntry, "", ""},
	}
	for i, w := range want {
		got := rep.Rows[i]
		if got.State != w.state || got.Reason != w.reason {
			t.Errorf("plan %d = %s (%s), want %s (%s)", i+1, got.State, got.Reason, w.state, w.reason)
		}
		entry := ""
		if got.EntryBarOpen != nil {
			entry = got.EntryBarOpen.Format("2006-01-02")
		}
		if entry != w.entryBar {
			t.Errorf("plan %d entry bar = %q, want %q", i+1, entry, w.entryBar)
		}
		if (got.R == nil) != (w.r == "") || (got.R != nil && *got.R != w.r) {
			t.Errorf("plan %d R = %v, want %q", i+1, got.R, w.r)
		}
		t.Logf("plan %d: %s (%s) entered=%v entry_bar=%q R=%v", i+1, got.State, got.Reason, got.Entered, entry, got.R)
	}
	// a gap in the stored daily bars before the 12-03 decision makes the plans unknown, never a loss
	delete(bars, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	gap := Score(context.Background(), reader, plans[:1], now)
	if gap.Rows[0].State != StateUnknown || gap.Rows[0].Reason != ReasonBarMissing {
		t.Errorf("with a missing bar: %s (%s), want unknown", gap.Rows[0].State, gap.Rows[0].Reason)
	}
}

type planStockSource func(context.Context, chartseries.Request) (chartseries.Result, error)

func (f planStockSource) ReadChart(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
	return f(ctx, q)
}

func TestStockPlanRange(t *testing.T) {
	p := longPlan("touch", "none", "130")
	p.Symbol, p.TF = "NASDAQ:MSFT", "1d"
	p.PublishedAt = time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	end := p.PublishedAt
	var rows []chartseries.Row
	for i := 0; i < 60; i++ {
		end = chartseries.DailyEndAfter("us", end)
		rows = append(rows, chartseries.Row{At: chartseries.StockOpen("us", end), Venue: "NASD", Open: "113", High: "115", Low: "105", Close: "112", Volume: "10"})
	}
	p.ExpiresAt = end
	reads := 0
	source := planStockSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		reads++
		return chartseries.Result{Bars: chartseries.Daily(q, rows)}, nil
	})
	run := func(reader predictionscore.Reader) Scored {
		return Score(context.Background(), reader, []predictions.PlanRow{p}, end).Rows[0]
	}
	reader := predictionscore.Reader{Stored: source}
	got := run(reader)
	if reads > 3 || len(got.Bars) != 60 || got.State != StateExpiredOpen || *got.EntryBarOpen != p.PublishedAt || *got.ExitBarOpen != end.Truncate(24*time.Hour) {
		t.Fatalf("reads %d bars %d score %+v", reads, len(got.Bars), got)
	}
	rows[40].High = ""
	got = run(reader)
	if !got.Entered || got.Reason != ReasonCoverageUnknown {
		t.Fatalf("partial %+v", got)
	}
	if got = run(predictionscore.Reader{}); got.Reason != ReasonNotConfigured {
		t.Errorf("nil store %+v", got)
	}
	reader.Stored = planStockSource(func(context.Context, chartseries.Request) (chartseries.Result, error) {
		return chartseries.Result{}, errors.New("failed read")
	})
	if got = run(reader); got.Reason != ReasonSourceError {
		t.Errorf("failed store %+v", got)
	}
}
