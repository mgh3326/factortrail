package chartseries

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

var directStart = at("2026-03-01T00:00:00Z")

// countingAPI is a synthetic chart API over one minute tape. Its direct 1h and
// 4h bars are built from the same minutes, so the two agree by construction.
// A minute missing from the tape is a minute without a trade. slots, when an
// open is named, replaces the direct answer of that slot.
type countingAPI struct {
	mu      sync.Mutex
	queries []chartapi.Query
	minutes map[time.Time]chartapi.Bar
	slots   map[time.Time]chartapi.BarStatus
	fill    chartapi.FillState
}

func (f *countingAPI) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, q)
	var out chartapi.Response
	step := map[chartapi.Interval]time.Duration{chartapi.Interval1m: time.Minute, chartapi.Interval1h: time.Hour, chartapi.Interval4h: 4 * time.Hour}[q.Interval]
	if step == 0 {
		return out, chartapi.ErrInvalid
	}
	if q.Interval.Direct() {
		out.Fill = f.fill
	}
	for t := q.From; t.Before(q.To); t = t.Add(step) {
		out.Bars = append(out.Bars, f.answer(q.Interval, t.UTC(), step))
	}
	return out, nil
}

func (f *countingAPI) answer(interval chartapi.Interval, open time.Time, step time.Duration) chartapi.BarStatus {
	if interval.Direct() {
		if bs, ok := f.slots[open]; ok {
			bs.Time = open
			return bs
		}
	}
	var bar *chartapi.Bar
	var high, low, volume float64
	for m := open; m.Before(open.Add(step)); m = m.Add(time.Minute) {
		b, ok := f.minutes[m]
		if !ok {
			continue
		}
		h, _ := strconv.ParseFloat(b.High, 64)
		l, _ := strconv.ParseFloat(b.Low, 64)
		v, _ := strconv.ParseFloat(b.Volume, 64)
		if bar == nil {
			bar = &chartapi.Bar{Open: b.Open, High: b.High, Low: b.Low}
			high, low = h, l
		}
		if h > high {
			high, bar.High = h, b.High
		}
		if l < low {
			low, bar.Low = l, b.Low
		}
		bar.Close = b.Close
		volume += v
	}
	if bar == nil {
		return chartapi.BarStatus{Time: open, Status: chartapi.StatusNoTrade}
	}
	// The exchange pads a volume to eight decimals.
	bar.Volume = strconv.FormatFloat(volume, 'f', 8, 64)
	return chartapi.BarStatus{Time: open, Status: chartapi.StatusConfirmed, Bar: bar}
}

// asked lists the requests as "interval from to", oldest range first.
func (f *countingAPI) asked() []string {
	out := make([]string, 0, len(f.queries))
	for _, q := range f.queries {
		out = append(out, fmt.Sprintf("%s %s %s", q.Interval, q.From.UTC().Format("01-02T15:04:05"), q.To.UTC().Format("01-02T15:04:05")))
	}
	slices.SortFunc(out, func(a, b string) int { return slices.Compare([]byte(a[3:]), []byte(b[3:])) })
	return out
}

func (f *countingAPI) count() (direct, minute int) {
	for _, q := range f.queries {
		if q.Interval == chartapi.Interval1m {
			minute++
		} else {
			direct++
		}
	}
	return direct, minute
}

func flatBar(price string) chartapi.Bar {
	return chartapi.Bar{Open: price, High: price, Low: price, Close: price, Volume: "0.25000000"}
}

// everyMinute trades every minute of [from, until) but those of each fifth 4h
// slot, which has no trade at all.
func everyMinute(from, until time.Time) map[time.Time]chartapi.Bar {
	out := map[time.Time]chartapi.Bar{}
	for i, m := 0, from; m.Before(until); i, m = i+1, m.Add(time.Minute) {
		if i/240%5 == 4 {
			continue
		}
		price := strconv.Itoa(1000 + i%97)
		out[m] = chartapi.Bar{Open: price + ".50000000", High: strconv.Itoa(1100 + i%89), Low: strconv.Itoa(900 - i%83), Close: price, Volume: "0.10000000"}
	}
	return out
}

// tape trades twice in most hours of [from, until). Every seventh hour and the
// 4h slot starting 16h after from have no trade.
func tape(from, until time.Time) map[time.Time]chartapi.Bar {
	out := map[time.Time]chartapi.Bar{}
	add := func(m time.Time, b chartapi.Bar) {
		if m.Before(until) {
			out[m] = b
		}
	}
	for i, hour := 0, from; hour.Before(until); i, hour = i+1, hour.Add(time.Hour) {
		if i%7 == 3 || i >= 16 && i < 20 {
			continue
		}
		open := strconv.Itoa(1000 + i)
		add(hour.Add(2*time.Minute), chartapi.Bar{Open: open + ".50000000", High: strconv.Itoa(1010 + i), Low: strconv.Itoa(990 + i), Close: open, Volume: "0.10000000"})
		add(hour.Add(41*time.Minute), chartapi.Bar{Open: open, High: strconv.Itoa(1020 + i%5), Low: strconv.Itoa(980 + i%3), Close: open + ".25000000", Volume: "0.20000000"})
	}
	return out
}

func upbitRequest(tf string, from, until, asOf time.Time) Request {
	return Request{Market: "crypto", Symbol: "KRW-BTC", TF: tf, From: from, Until: until, AsOf: asOf}
}

// A live chart reads no minutes (hk 10410): 160 days is four requests of 1h
// bars or one of 4h, up to the last slot that ended by AsOf.
func TestUpbitHourChartsReadDirectBars(t *testing.T) {
	asOf := at("2026-08-08T10:30:15Z")
	from := asOf.Add(-160 * 24 * time.Hour)
	for _, tc := range []struct {
		tf       string
		interval chartapi.Interval
		step     time.Duration
		direct   int
	}{
		{"1h", chartapi.Interval1h, time.Hour, 4},
		{"4h", chartapi.Interval4h, 4 * time.Hour, 1},
		{"12h", chartapi.Interval1h, time.Hour, 4},
	} {
		// The board's live window ends at a later midnight, not at AsOf.
		for name, until := range map[string]time.Time{"until now": asOf, "until past now": at("2026-08-08T19:00:00Z")} {
			t.Run(tc.tf+" "+name, func(t *testing.T) {
				api := &countingAPI{minutes: map[time.Time]chartapi.Bar{}}
				for h := from.Truncate(time.Hour); h.Before(asOf); h = h.Add(time.Hour) {
					api.minutes[h] = flatBar("7")
				}
				res, err := Readers{API: api}.ReadChart(context.Background(), upbitRequest(tc.tf, from, until, asOf))
				if err != nil || len(res.Bars) == 0 {
					t.Fatalf("bars = %d, err = %v", len(res.Bars), err)
				}
				direct, minute := api.count()
				if direct != tc.direct || minute != 0 {
					t.Fatalf("direct = %d, minute = %d, requests = %v", direct, minute, api.asked())
				}
				newest := from
				for _, q := range api.queries {
					if q.Interval != tc.interval || q.To.Sub(q.From) > 1000*tc.step || q.Venue != "upbit" || q.Symbol != "KRW-BTC" || q.Session != "" || q.NoFill {
						t.Fatalf("request = %+v", q)
					}
					if q.To.After(newest) {
						newest = q.To
					}
				}
				if !newest.Equal(asOf.Truncate(tc.step)) {
					t.Fatalf("read up to %v, want the last slot ended by AsOf: %v", newest, api.asked())
				}
			})
		}
	}
}

// The direct rows of the table of hk 10410 choice 2. The read is three 4h slots, the
// middle one under test, with AsOf on the last slot's end.
func TestUpbitDirectSlotTable(t *testing.T) {
	slot := func(i int) time.Time { return directStart.Add(time.Duration(i) * 4 * time.Hour) }
	values := &chartapi.Bar{Open: "5", High: "6", Low: "4", Close: "5.5", Volume: "2.50000000"}
	read := func(t *testing.T, middle chartapi.BarStatus, absent bool) (fillwireRead, *countingAPI) {
		t.Helper()
		api := &countingAPI{minutes: map[time.Time]chartapi.Bar{}, slots: map[time.Time]chartapi.BarStatus{slot(1): middle}}
		for i := range 3 {
			api.minutes[slot(i)] = flatBar("1")
		}
		var src chartapi.Source = api
		if absent {
			src = apiFunc(func(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
				resp, err := api.Bars(ctx, q)
				resp.Bars = slices.DeleteFunc(resp.Bars, func(b chartapi.BarStatus) bool { return b.Time.Equal(slot(1)) })
				return resp, err
			})
		}
		r := Readers{API: src}
		return r.readFillwire(context.Background(), upbitRequest("4h", slot(0), slot(3), slot(3))), api
	}
	neighbours := func(t *testing.T, bars []Bar) {
		t.Helper()
		if barAt(bars, "upbit", "", slot(0)) == nil || barAt(bars, "upbit", "", slot(2)) == nil {
			t.Fatalf("neighbour bars missing: %+v", bars)
		}
	}

	t.Run("confirmed with prices is a complete bar", func(t *testing.T) {
		got, api := read(t, chartapi.BarStatus{Status: chartapi.StatusConfirmed, Bar: values}, false)
		neighbours(t, got.bars)
		want := Bar{Row: Row{At: slot(1), Venue: "upbit", Open: "5", High: "6", Low: "4", Close: "5.5", Volume: "2.5"},
			End: slot(2), Expected: 240, Present: 240, Complete: true}
		if b := barAt(got.bars, "upbit", "", slot(1)); b == nil || *b != want {
			t.Fatalf("bar = %+v, want %+v", b, want)
		}
		if direct, minute := api.count(); direct != 1 || minute != 0 {
			t.Fatalf("requests = %v", api.asked())
		}
	})
	t.Run("no_trade is no bar and a covered slot", func(t *testing.T) {
		got, _ := read(t, chartapi.BarStatus{Status: chartapi.StatusNoTrade}, false)
		neighbours(t, got.bars)
		if len(got.bars) != 2 || !got.bars[1].NoTradeGap {
			t.Fatalf("bars = %+v, want two with a proven gap", got.bars)
		}
	})
	for _, tc := range []struct {
		name   string
		slot   chartapi.BarStatus
		absent bool
	}{
		{name: "incomplete with values", slot: chartapi.BarStatus{Status: chartapi.StatusIncomplete, Bar: values}},
		{name: "incomplete without values", slot: chartapi.BarStatus{Status: chartapi.StatusIncomplete}},
		{name: "forming with values", slot: chartapi.BarStatus{Status: chartapi.StatusForming, Bar: values}},
		{name: "not_collected", slot: chartapi.BarStatus{Status: chartapi.StatusNotCollected}},
		{name: "confirmed without values", slot: chartapi.BarStatus{Status: chartapi.StatusConfirmed}},
		{name: "confirmed with an unreadable price", slot: chartapi.BarStatus{Status: chartapi.StatusConfirmed, Bar: &chartapi.Bar{Open: "x", High: "6", Low: "4", Close: "5"}}},
		{name: "absent", absent: true},
	} {
		t.Run("anything else is no bar and not covered: "+tc.name, func(t *testing.T) {
			got, _ := read(t, tc.slot, tc.absent)
			neighbours(t, got.bars)
			if len(got.bars) != 2 || got.bars[1].NoTradeGap {
				t.Fatalf("bars = %+v, want two with an unproven gap", got.bars)
			}
		})
	}
}

// The one read of minutes left (hk 10410): a slot that Until cuts and AsOf has
// passed. Its bar is the one the minute path gives, read no further than the
// minute path reads, and its direct bar is never asked for.
func TestUpbitSlotCutByUntil(t *testing.T) {
	slot := directStart.Add(8 * time.Hour)
	later := &chartapi.Bar{Open: "999999", High: "999999", Low: "999999", Close: "999999", Volume: "999999"}
	for _, tc := range []struct {
		name     string
		from     time.Time
		until    time.Duration // after the slot's open
		asOf     time.Duration // after the slot's open
		minutes  string        // the one 1m request, "" for none
		complete bool
	}{
		{"read ends inside the slot", directStart, 30 * time.Minute, 24 * time.Hour, "1m 03-01T08:00:00 03-01T09:30:00", false},
		{"read reaches past the slot", directStart, 210 * time.Minute, 24 * time.Hour, "1m 03-01T08:00:00 03-01T12:00:00", true},
		{"AsOf at the slot end", directStart, 30 * time.Minute, 4 * time.Hour, "1m 03-01T08:00:00 03-01T09:30:00", false},
		{"AsOf inside the slot", directStart, 30 * time.Minute, 3 * time.Hour, "", false},
		{"Until at the slot open", directStart, 0, 24 * time.Hour, "", false},
		{"From inside the slot", slot.Add(time.Minute), 30 * time.Minute, 24 * time.Hour, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := upbitRequest("4h", tc.from, slot.Add(tc.until), slot.Add(tc.asOf))
			api := &countingAPI{minutes: tape(directStart, directStart.Add(24*time.Hour)),
				slots: map[time.Time]chartapi.BarStatus{slot: {Status: chartapi.StatusConfirmed, Bar: later}}}
			old := Readers{API: api}.readFillwire(context.Background(), minutePath(q))
			api.queries = nil
			got := Readers{API: api}.readFillwire(context.Background(), q)
			var minutes []string
			for _, request := range api.asked() {
				if request[:2] == "1m" {
					minutes = append(minutes, request)
				}
			}
			want := []string{}
			if tc.minutes != "" {
				want = []string{tc.minutes}
			}
			if !slices.Equal(minutes, want) {
				t.Fatalf("1m requests = %q, want %q (all %v)", minutes, want, api.asked())
			}
			b := barAt(got.bars, "upbit", "", slot)
			if tc.minutes == "" {
				if b != nil {
					t.Fatalf("bar = %+v, want none", b)
				}
				return
			}
			before := barAt(old.bars, "upbit", "", slot)
			if b == nil || before == nil || *b != *before || b.Complete != tc.complete || b.High == "999999" {
				t.Fatalf("bar = %+v, minute path %+v", b, before)
			}
			for _, query := range api.queries {
				if query.Interval.Direct() && query.To.After(slot) {
					t.Fatalf("a direct request reaches the cut slot: %v", api.asked())
				}
			}
		})
	}
}

// minutePath is the read of fd3a4a4: a series Direct does not name is folded
// from 1m bars, under the same venue.
func minutePath(q Request) Request {
	q.Symbol = "BTC-ETH"
	return q
}

func TestUpbitDirectBarsEqualTheMinutePath(t *testing.T) {
	end := directStart.Add(6 * 24 * time.Hour)
	for _, tc := range []struct {
		name              string
		from, until, asOf time.Time
		now               time.Time // no minute from here on has traded yet
		completeOnly      bool
	}{
		{name: "closed range", from: directStart, until: end, asOf: end.Add(48 * time.Hour), now: end.Add(time.Hour)},
		{name: "unaligned ends", from: directStart.Add(90 * time.Minute), until: end.Add(-5 * time.Hour), asOf: end, now: end},
		{name: "open slot", from: directStart, until: end, asOf: end.Add(-30 * time.Minute), now: end.Add(-30 * time.Minute)},
		{name: "read ends inside a slot before AsOf", from: directStart, until: end.Add(-11*time.Hour + 30*time.Minute), asOf: end, now: end},
		{name: "Until in the last hour of a 12h bar", from: directStart, until: end.Add(-30 * time.Minute), asOf: end, now: end},
		{name: "complete only", from: directStart, until: end.Add(-11*time.Hour + 30*time.Minute), asOf: end, now: end, completeOnly: true},
	} {
		for _, tf := range []string{"1h", "4h", "12h"} {
			for _, dense := range []bool{true, false} {
				name := tc.name + " " + tf + " sparse minutes"
				if dense {
					name = tc.name + " " + tf + " every minute"
				}
				t.Run(name, func(t *testing.T) {
					q := upbitRequest(tf, tc.from, tc.until, tc.asOf)
					q.CompleteOnly = tc.completeOnly
					api := &countingAPI{minutes: tape(directStart, tc.now)}
					if dense {
						api.minutes = everyMinute(directStart, tc.now)
					}
					old, err := Readers{API: api}.ReadChart(context.Background(), minutePath(q))
					if err != nil {
						t.Fatal(err)
					}
					if direct, _ := api.count(); direct != 0 {
						t.Fatalf("minute path asked %v", api.asked())
					}
					api.queries = nil
					got, err := Readers{API: api}.ReadChart(context.Background(), q)
					if err != nil {
						t.Fatal(err)
					}
					if direct, _ := api.count(); direct == 0 {
						t.Fatalf("new path asked %v", api.asked())
					}
					// A direct 1h or 4h bar counts every minute of its slot as
					// present; the minute path counted the traded ones (hk 10410
					// choice 2). Only a bar built from minutes keeps that count.
					if !dense && tf != "12h" {
						for i := range min(len(got.Bars), len(old.Bars)) {
							if got.Bars[i].Complete && got.Bars[i].Present == got.Bars[i].Expected {
								old.Bars[i].Present = old.Bars[i].Expected
							}
						}
					}
					if len(got.Bars) == 0 || !slices.Equal(got.Bars, old.Bars) {
						t.Fatalf("%d bars, minute path %d; first difference %s", len(got.Bars), len(old.Bars), firstDifference(got.Bars, old.Bars))
					}
					gaps := 0
					for _, b := range got.Bars {
						if b.NoTradeGap {
							gaps++
						}
					}
					// A 12h bar folds the empty hours into itself.
					if tf != "12h" && gaps == 0 {
						t.Fatal("the tape left no proven gap to compare")
					}
				})
			}
		}
	}
}

func firstDifference(a, b []Bar) string {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return fmt.Sprintf("at %d: %+v vs %+v", i, a[i], b[i])
		}
	}
	return "in length"
}

// A slot with minutes without a trade (hk 10410): a direct candle carries no
// count of traded minutes, so Present is the minutes of the step where the
// minute path counted two. Every other field is equal.
func TestUpbitDirectBarCountsEveryMinutePresent(t *testing.T) {
	slot := directStart.Add(4 * time.Hour)
	api := &countingAPI{minutes: map[time.Time]chartapi.Bar{
		slot.Add(5 * time.Minute):  flatBar("7"),
		slot.Add(90 * time.Minute): flatBar("9"),
	}}
	q := upbitRequest("4h", slot, slot.Add(4*time.Hour), slot.Add(4*time.Hour))
	old := Readers{API: api}.readFillwire(context.Background(), minutePath(q))
	got := Readers{API: api}.readFillwire(context.Background(), q)
	if len(old.bars) != 1 || len(got.bars) != 1 {
		t.Fatalf("bars = %+v, minute path %+v", got.bars, old.bars)
	}
	if old.bars[0].Present != 2 || got.bars[0].Present != 240 || got.bars[0].Expected != 240 {
		t.Fatalf("present = %d, minute path %d", got.bars[0].Present, old.bars[0].Present)
	}
	old.bars[0].Present = got.bars[0].Present
	if got.bars[0] != old.bars[0] {
		t.Fatalf("bar = %+v, minute path %+v", got.bars[0], old.bars[0])
	}
}

// AsOf inside a closed 4h slot (hk 10410): the slot has no bar, as before. It
// is read neither as a direct bar nor as minutes, so none of its prices can
// show in a replay.
func TestUpbitAsOfInsideAClosedSlotShowsNothingFromIt(t *testing.T) {
	slot := directStart.Add(8 * time.Hour)
	asOf := slot.Add(90 * time.Minute)
	later := &chartapi.Bar{Open: "999999", High: "999999", Low: "999999", Close: "999999", Volume: "999999"}
	api := &countingAPI{minutes: tape(directStart, slot.Add(4*time.Hour)),
		slots: map[time.Time]chartapi.BarStatus{slot: {Status: chartapi.StatusConfirmed, Bar: later}}}
	res, err := Readers{API: api}.ReadChart(context.Background(), upbitRequest("4h", directStart, directStart.Add(24*time.Hour), asOf))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"4h 03-01T00:00:00 03-01T08:00:00"}; !slices.Equal(api.asked(), want) {
		t.Fatalf("requests = %v, want %v", api.asked(), want)
	}
	if len(res.Bars) != 2 || !res.Bars[1].At.Equal(directStart.Add(4*time.Hour)) {
		t.Fatalf("bars = %+v, want the two closed before AsOf", res.Bars)
	}
	for _, b := range res.Bars {
		if b.End.After(asOf) || b.High == "999999" {
			t.Fatalf("bar past AsOf = %+v", b)
		}
	}
}

func TestUpbitFailedDirectFill(t *testing.T) {
	slot := func(i int) time.Time { return directStart.Add(time.Duration(i) * 4 * time.Hour) }
	q := upbitRequest("4h", slot(0), slot(4), slot(4))
	stored := func(i int, price string) Bar {
		return Bar{Row: Row{At: slot(i), Venue: "upbit", Open: price, High: price, Low: price, Close: price, Volume: "1"}, End: slot(i + 1), Complete: true}
	}
	store := func(reads *int) Source {
		return storedFunc(func(context.Context, Request) (Result, error) {
			*reads++
			return Result{Source: Database, Bars: []Bar{stored(0, "70"), stored(1, "71"), stored(2, "72")}}, nil
		})
	}
	for _, state := range []chartapi.FillState{chartapi.FillTimeout, chartapi.FillRateLimited, chartapi.FillBusy, chartapi.FillErrorState, chartapi.FillUnavailable} {
		t.Run(string(state), func(t *testing.T) {
			api := &countingAPI{fill: state,
				minutes: map[time.Time]chartapi.Bar{slot(0): flatBar("1"), slot(1): flatBar("2"), slot(3): flatBar("4")},
				slots:   map[time.Time]chartapi.BarStatus{slot(2): {Status: chartapi.StatusIncomplete}}}
			reads := 0
			r := Readers{API: api, Stored: store(&reads)}
			res, err := r.ReadChart(context.Background(), q)
			if err != nil || res.Source != Database || len(res.Bars) != 3 || res.Bars[0].Open != "70" || reads != 1 {
				t.Fatalf("source = %s, reads = %d, bars = %+v, err = %v", res.Source, reads, res.Bars, err)
			}

			complete := q
			complete.CompleteOnly = true
			res, err = r.ReadChart(context.Background(), complete)
			if err != nil || res.Source != Fillwire {
				t.Fatalf("source = %s, err = %v", res.Source, err)
			}
			var got []string
			for _, b := range res.Bars {
				got = append(got, b.At.Format("15:04")+" "+b.Close)
			}
			// Direct bars for the slots that came, the stored one for the other.
			if want := []string{"00:00 1", "04:00 2", "08:00 72", "12:00 4"}; !slices.Equal(got, want) {
				t.Fatalf("bars = %q, want %q", got, want)
			}

			// Without a stored series there is nothing to serve instead.
			if _, err := (Readers{API: api}).ReadChart(context.Background(), q); err == nil {
				t.Fatal("a failed read was served")
			}
		})
	}

	// A failed fill that still answered every slot, and an unanswered slot
	// under a fill that did not fail, are served as they are.
	for _, tc := range []struct {
		name  string
		fill  chartapi.FillState
		slots map[time.Time]chartapi.BarStatus
		want  int
	}{
		{"all slots answered", chartapi.FillTimeout, map[time.Time]chartapi.BarStatus{slot(2): {Status: chartapi.StatusNoTrade}}, 3},
		{"partial fill", chartapi.FillPartial, map[time.Time]chartapi.BarStatus{slot(2): {Status: chartapi.StatusIncomplete}}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &countingAPI{fill: tc.fill, slots: tc.slots,
				minutes: map[time.Time]chartapi.Bar{slot(0): flatBar("1"), slot(1): flatBar("2"), slot(3): flatBar("4")}}
			reads := 0
			res, err := (Readers{API: api, Stored: store(&reads)}).ReadChart(context.Background(), q)
			if err != nil || res.Source != Fillwire || len(res.Bars) != tc.want || reads != 0 {
				t.Fatalf("source = %s, reads = %d, bars = %+v, err = %v", res.Source, reads, res.Bars, err)
			}
		})
	}
}

// A refused direct read is not asked again as minutes: the venue failed.
func TestUpbitRefusedDirectReadHasNoMinuteFallback(t *testing.T) {
	var mu sync.Mutex
	var asked []chartapi.Interval
	api := apiFunc(func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, q.Interval)
		return chartapi.Response{}, chartapi.ErrInvalid
	})
	reads := 0
	res, err := Readers{API: api, Stored: storedFunc(func(context.Context, Request) (Result, error) {
		reads++
		return Result{Source: Database}, nil
	})}.ReadChart(context.Background(), upbitRequest("4h", directStart, directStart.Add(24*time.Hour), directStart.Add(24*time.Hour)))
	if err != nil || res.Source != Database || reads != 1 || !slices.Equal(asked, []chartapi.Interval{chartapi.Interval4h}) {
		t.Fatalf("source = %s, reads = %d, requests = %v, err = %v", res.Source, reads, asked, err)
	}
}
