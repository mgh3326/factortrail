package chartseries

import (
	"reflect"
	"strconv"
	"testing"
	"time"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// AT origin/main tests/services/retro_v1/test_get_bars_aggregated.py
// test_crypto_1h_and_4h_are_utc_aligned_and_ohlcv_is_exact.
func TestATAggregationCrypto(t *testing.T) {
	q := Request{Market: "crypto", From: at("2026-11-24T15:00:00Z"), Until: at("2026-11-25T15:00:00Z"), AsOf: at("2026-11-26T00:00:00Z")}
	rows := []Row{
		{At: q.From.Add(30 * time.Minute), Venue: "upbit", Open: "90", High: "90", Low: "90", Close: "90", Volume: "1.5"},
		{At: q.From.Add(70 * time.Minute), Venue: "upbit", Open: "99.5", High: "101", Low: "98", Close: "100", Volume: "2"},
		{At: q.From.Add(299 * time.Minute), Venue: "upbit", Open: "102", High: "104", Low: "101.5", Close: "103", Volume: "0.25"},
		{At: q.From.Add(5 * time.Hour), Venue: "upbit", Open: "105", High: "105", Low: "105", Close: "105", Volume: "3"},
	}
	got, unaligned := Aggregate(q, rows, 4*time.Hour, nil, time.Time{})
	if len(got) != 2 || unaligned != 0 {
		t.Fatalf("bars=%+v unaligned=%d", got, unaligned)
	}
	b := got[0]
	if b.At != q.From.Add(time.Hour) || b.Open != "99.5" || b.High != "104" || b.Low != "98" || b.Close != "103" ||
		b.Volume != "2.25" || b.Expected != 240 || b.Present != 2 || b.Complete {
		t.Fatalf("first bucket = %+v", b)
	}
	closed, _ := Aggregate(q, rows, 4*time.Hour, nil, b.End)
	if len(closed) != 1 {
		t.Fatalf("truncated range returned %+v", closed)
	}
}

// AT test_get_bars_aggregated.py: KRX, NTX, XNYS regular and postmarket.
func TestATAggregationSessionEdges(t *testing.T) {
	for _, tc := range []struct {
		market, segment, minute, start, end string
		terminal                            bool
	}{
		{"kr", "KRX_REGULAR", "2026-11-25T06:29:00Z", "2026-11-25T06:00:00Z", "2026-11-25T06:30:00Z", true},
		{"kr", "NXT_POST", "2026-11-25T06:40:00Z", "2026-11-25T06:40:00Z", "2026-11-25T07:40:00Z", false},
		{"us", "US_REGULAR", "2026-11-25T15:29:00Z", "2026-11-25T14:30:00Z", "2026-11-25T15:30:00Z", false},
		{"us", "US_POST", "2026-11-26T00:59:00Z", "2026-11-26T00:00:00Z", "2026-11-26T01:00:00Z", true},
		{"us", "US_REGULAR", "2026-11-27T17:59:00Z", "2026-11-27T17:30:00Z", "2026-11-27T18:00:00Z", true},
	} {
		start, end, terminal := Align(tc.market, tc.segment, at(tc.minute), time.Hour)
		if !start.Equal(at(tc.start)) || !end.Equal(at(tc.end)) || terminal != tc.terminal {
			t.Errorf("%s %s got %s–%s terminal=%v", tc.segment, tc.minute, start, end, terminal)
		}
	}
	if start, _, _ := Align("us", "US_DAY", at("2026-11-25T14:30:00Z"), time.Hour); !start.IsZero() {
		t.Fatalf("unknown day market aligned at %v", start)
	}
	for _, tc := range []struct {
		market, segment, minute, start, end string
		terminal                            bool
	}{
		{"kr", "KRX_REGULAR", "2026-11-25T05:00:00Z", "2026-11-25T04:00:00Z", "2026-11-25T06:30:00Z", true},
		{"us", "US_REGULAR", "2026-11-25T15:00:00Z", "2026-11-25T14:30:00Z", "2026-11-25T18:30:00Z", false},
	} {
		start, end, terminal := Align(tc.market, tc.segment, at(tc.minute), 4*time.Hour)
		if !start.Equal(at(tc.start)) || !end.Equal(at(tc.end)) || terminal != tc.terminal {
			t.Errorf("4h %s %s got %s–%s terminal=%v", tc.segment, tc.minute, start, end, terminal)
		}
	}
}

// US_DAY opens 20:00 ET on D-1 and closes 04:00 ET on the KST date D of at,
// so it follows US daylight time instead of a fixed KST window.
func TestAlignUSDayFollowsEasternTime(t *testing.T) {
	for _, tc := range []struct {
		name, minute, start, end string
	}{
		{"summer open", "2026-07-15T09:30:00+09:00", "2026-07-15T09:00:00+09:00", "2026-07-15T10:00:00+09:00"},
		{"winter", "2026-12-10T10:30:00+09:00", "2026-12-10T10:00:00+09:00", "2026-12-10T11:00:00+09:00"},
		{"summer after close", "2026-07-15T17:30:00+09:00", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start, end, ends := Align("us", "US_DAY", at(tc.minute), time.Hour)
			if tc.start == "" {
				if !start.IsZero() || !end.IsZero() || ends {
					t.Fatalf("Aligned(%s) = %s–%s ends=%v, want unaligned", tc.minute, start, end, ends)
				}
				return
			}
			if !start.Equal(at(tc.start)) || !end.Equal(at(tc.end)) || ends {
				t.Fatalf("Aligned(%s) = %s–%s ends=%v, want %s–%s", tc.minute, start, end, ends, tc.start, tc.end)
			}
		})
	}
}

func TestFoldCompleteHoursUsesUTCBucketsAndDropsIncomplete(t *testing.T) {
	base := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	hour := func(i int) Bar {
		open := strconv.Itoa(100 + i)
		return Bar{
			Row: Row{At: base.Add(time.Duration(i) * time.Hour), Venue: "upbit",
				Open: open, High: strconv.Itoa(101 + i), Low: strconv.Itoa(99 + i), Close: strconv.Itoa(100 + i), Volume: "1"},
			End: base.Add(time.Duration(i+1) * time.Hour), Complete: true, Expected: 60, Present: 60,
		}
	}
	newHours := func() []Bar {
		out := make([]Bar, 0, 24)
		for i := 0; i < 24; i++ {
			out = append(out, hour(i))
		}
		return out
	}
	q := Request{Market: "crypto", Symbol: "KRW-BTC", TF: "12h", From: base, Until: base.Add(24 * time.Hour), AsOf: base.Add(24 * time.Hour)}

	full := FoldCompleteHours(q, newHours(), nil, time.Time{})
	if len(full) != 2 {
		t.Fatalf("full day folded into %d bars, want 2", len(full))
	}
	first := full[0]
	if !first.At.Equal(base) || !first.End.Equal(base.Add(12*time.Hour)) {
		t.Fatalf("first bucket %s..%s, want UTC %s..%s", first.At, first.End, base, base.Add(12*time.Hour))
	}
	if first.Open != "100" || first.High != "112" || first.Low != "99" || first.Close != "111" || first.Volume != "12" ||
		first.Expected != 12 || first.Present != 12 || !first.Complete {
		t.Errorf("folded first bar = %+v", first)
	}
	second := full[1]
	if !second.At.Equal(base.Add(12*time.Hour)) || !second.End.Equal(base.Add(24*time.Hour)) {
		t.Errorf("second bucket %s..%s is not the UTC afternoon bucket", second.At, second.End)
	}

	for _, missing := range []bool{false, true} {
		rows := newHours()
		if missing {
			rows = append(rows[:15], rows[16:]...)
		} else {
			rows[15].Complete = false
		}
		folded := FoldCompleteHours(q, rows, nil, time.Time{})
		if len(folded) != 1 || !folded[0].At.Equal(base) {
			t.Errorf("missing=%v incomplete afternoon bucket folded into %+v", missing, folded)
		}
	}
}

func twelveHourHours(base time.Time, venue string, skip ...int) []Bar {
	skipped := map[int]bool{}
	for _, i := range skip {
		skipped[i] = true
	}
	var out []Bar
	for i := range 12 {
		if skipped[i] {
			continue
		}
		out = append(out, Bar{
			Row: Row{At: base.Add(time.Duration(i) * time.Hour), Venue: venue, Source: "upbit_rest",
				Open: strconv.Itoa(100 + i), High: strconv.Itoa(101 + i), Low: strconv.Itoa(99 + i),
				Close: strconv.Itoa(100 + i), Volume: "1"},
			End: base.Add(time.Duration(i+1) * time.Hour), Complete: true, Expected: 60, Present: 60,
		})
	}
	return out
}

func TestFoldCompleteHoursCountsProvenEmptyUpbitHours(t *testing.T) {
	base := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	q := Request{Market: "crypto", Symbol: "KRW-BTC", TF: "12h", From: base, Until: base.Add(12 * time.Hour), AsOf: base.Add(12 * time.Hour)}
	coverage := []Span{{From: base, Until: base.Add(12 * time.Hour)}}
	for _, empty := range []int{0, 5, 11} {
		got := FoldCompleteHours(q, twelveHourHours(base, "upbit", empty), coverage, time.Time{})
		if len(got) != 1 {
			t.Fatalf("empty hour %d folded into %d bars, want 1: %+v", empty, len(got), got)
		}
		first, last := 0, 11
		if empty == 0 {
			first = 1
		}
		if empty == 11 {
			last = 10
		}
		b := got[0]
		if !b.At.Equal(base) || !b.End.Equal(base.Add(12*time.Hour)) || !b.Complete ||
			b.Open != strconv.Itoa(100+first) || b.High != strconv.Itoa(101+last) ||
			b.Low != strconv.Itoa(99+first) || b.Close != strconv.Itoa(100+last) ||
			b.Volume != "11" || b.Source != "upbit_rest" || b.Expected != 12 || b.Present != 11 {
			t.Errorf("empty hour %d folded bar = %+v", empty, b)
		}
	}
}

func TestFoldCompleteHoursRejectsUnprovenUpbitHours(t *testing.T) {
	base := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	q := Request{Market: "crypto", Symbol: "KRW-BTC", TF: "12h", From: base, Until: base.Add(12 * time.Hour), AsOf: base.Add(12 * time.Hour)}
	full := []Span{{From: base, Until: base.Add(12 * time.Hour)}}
	missing := twelveHourHours(base, "upbit", 5)
	incomplete := twelveHourHours(base, "upbit")
	incomplete[5].Complete = false
	for _, tc := range []struct {
		name     string
		hours    []Bar
		coverage []Span
	}{
		{"no coverage", missing, nil},
		{"partial coverage", missing, []Span{{From: base.Add(5 * time.Hour), Until: base.Add(5*time.Hour + 30*time.Minute)}}},
		{"incomplete hour", incomplete, full},
		{"twelve covered empty hours", nil, full},
	} {
		if got := FoldCompleteHours(q, tc.hours, tc.coverage, time.Time{}); len(got) != 0 {
			t.Errorf("%s folded into %+v, want no bar", tc.name, got)
		}
	}
}

func TestFoldCompleteHoursNeverCountsCoverageForOtherVenues(t *testing.T) {
	base := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	q := Request{Market: "crypto", Symbol: "BTCUSDT", TF: "12h", From: base, Until: base.Add(12 * time.Hour), AsOf: base.Add(12 * time.Hour)}
	coverage := []Span{{From: base, Until: base.Add(12 * time.Hour)}}
	if got := FoldCompleteHours(q, twelveHourHours(base, "binance", 5), coverage, time.Time{}); len(got) != 0 {
		t.Fatalf("binance gap folded into %+v, want no bar", got)
	}
	if got := FoldCompleteHours(q, twelveHourHours(base, "binance"), coverage, time.Time{}); len(got) != 1 {
		t.Fatalf("binance full window folded into %+v, want one bar", got)
	}
}

func TestFoldCompleteHoursDoesNotCountHoursAfterLoadedMinute(t *testing.T) {
	base := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	q := Request{Market: "crypto", Symbol: "KRW-BTC", TF: "12h", From: base, Until: base.Add(12 * time.Hour), AsOf: base.Add(12 * time.Hour)}
	coverage := []Span{{From: base, Until: base.Add(12 * time.Hour)}}
	hours := twelveHourHours(base, "upbit", 11)
	if got := FoldCompleteHours(q, hours, coverage, base.Add(11*time.Hour+30*time.Minute)); len(got) != 0 {
		t.Errorf("hour after loaded minute folded into %+v, want no bar", got)
	}
	if got := FoldCompleteHours(q, hours, coverage, base.Add(12*time.Hour)); len(got) != 1 {
		t.Errorf("hour ending at loaded minute folded into %+v, want one bar", got)
	}
}

// AT test_pivot_levels.py: KRW-BTC fixture, one traded minute per hour.
func TestATGoldPivots(t *testing.T) {
	last := at("2026-12-12T11:00:00Z")
	q := Request{Market: "crypto", TF: "1h", From: at("2026-12-09T15:00:00Z"), Until: at("2026-12-12T15:00:00Z"), AsOf: last.Add(2 * time.Hour)}
	want := []Pivot{
		{Kind: "high", Price: "65873000", Venue: "upbit", At: at("2026-12-10T13:00:00Z"), ConfirmedAt: at("2026-12-10T16:00:00Z")},
		{Kind: "high", Price: "64743000", Venue: "upbit", At: at("2026-12-10T20:00:00Z"), ConfirmedAt: at("2026-12-10T23:00:00Z")},
		{Kind: "high", Price: "64642000", Venue: "upbit", At: at("2026-12-12T09:00:00Z"), ConfirmedAt: at("2026-12-12T12:00:00Z")},
		{Kind: "high", Price: "60000001", Venue: "upbit", At: last},
	}
	highs := map[time.Time]string{}
	for _, p := range want {
		highs[p.At] = p.Price
	}
	var rows []Row
	first := q.From.Add(-3 * time.Hour)
	for m := first; !m.After(last); m = m.Add(time.Hour) {
		high := highs[m]
		if high == "" {
			high = "60000000"
		}
		rows = append(rows, Row{At: m, Venue: "upbit", Open: "60000000", High: high, Low: "60000000", Close: "60000000"})
	}
	load := q
	load.From = q.From.Add(-2 * time.Hour)
	spans := Union([]Span{{first, q.From}, {q.From, last.Add(2 * time.Hour)}})
	bars, _ := Aggregate(load, rows, time.Hour, spans, time.Time{})
	if got := Detect(q, bars); !reflect.DeepEqual(got.Pivots, want) || got.Missing || got.Incomplete {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	early := q
	early.AsOf = last
	earlyWant := append([]Pivot(nil), want[:3]...)
	earlyWant[2].ConfirmedAt = time.Time{}
	if got := Detect(early, bars); !reflect.DeepEqual(got.Pivots, earlyWant) {
		t.Fatalf("early pivots %+v", got)
	}
	partial, _ := Aggregate(load, rows, time.Hour, []Span{{first, want[2].At.Add(30 * time.Minute)}}, time.Time{})
	if got := Detect(q, partial); !reflect.DeepEqual(got.Pivots, want[:2]) || !got.Incomplete {
		t.Fatalf("unproven coverage: %+v", got)
	}
	gap, _ := Aggregate(load, append(append([]Row(nil), rows[:len(rows)-2]...), rows[len(rows)-1]), time.Hour, spans, time.Time{})
	if got := Detect(q, gap); !reflect.DeepEqual(got.Pivots, want[:2]) || !got.Missing {
		t.Fatalf("hole: %+v", got)
	}
}

// AT test_pivot_levels.py: the Thursday holiday can be crossed, a missing
// Friday cannot, and the closing time is the regular exchange close.
func TestATDailyUSHoliday(t *testing.T) {
	q := Request{Market: "us", TF: "1d", From: at("2026-11-22T15:00:00Z").In(seoul), Until: at("2026-12-01T15:00:00Z").In(seoul), AsOf: at("2026-12-05T00:00:00Z")}
	var rows []Row
	for _, item := range []struct{ day, high string }{{"23", "10"}, {"24", "11"}, {"25", "15"}, {"27", "12"}, {"30", "11"}} {
		rows = append(rows, Row{At: at("2026-11-" + item.day + "T00:00:00Z"), Venue: "NYSE", Open: "10", High: item.high, Low: "9", Close: "10"})
	}
	bars := Daily(q, rows)
	got := Detect(q, bars)
	want := Pivot{Kind: "high", Price: "15", Venue: "NYSE", At: rows[2].At, ConfirmedAt: at("2026-11-30T21:00:00Z")}
	if len(got.Pivots) != 2 || !reflect.DeepEqual(got.Pivots[0], want) || !got.Pivots[1].ConfirmedAt.IsZero() || got.Missing {
		t.Fatalf("pivots = %+v", got)
	}
	gapped := append(append([]Bar(nil), bars[:3]...), bars[4])
	if got := Detect(q, gapped); len(got.Pivots) != 0 || !got.Missing {
		t.Fatalf("missing Friday = %+v", got)
	}
}

func TestStockAggregationCountsOnlyProvenEmptyMinutes(t *testing.T) {
	open := at("2026-11-18T14:30:00Z")
	close := open.Add(time.Hour)
	quiet := open.Add(23 * time.Minute)
	q := Request{Market: "us", From: open, Until: close, AsOf: close}
	var rows []Row
	for minute := open; minute.Before(close); minute = minute.Add(time.Minute) {
		if !minute.Equal(quiet) {
			rows = append(rows, Row{At: minute, Venue: "NYSE", Segment: "US_REGULAR",
				Open: "1", High: "2", Low: "1", Close: "1", Volume: "1"})
		}
	}
	for _, proven := range []bool{false, true} {
		var spans []Span
		if proven {
			spans = []Span{{From: quiet, Until: quiet.Add(time.Minute)}}
		}
		bars, _ := Aggregate(q, rows, time.Hour, spans, time.Time{})
		if len(bars) != 1 || bars[0].Complete != proven || bars[0].Present != 59 || bars[0].Volume != "59" {
			t.Fatalf("proven=%v aggregated %+v", proven, bars)
		}
	}
}

func TestKRXFirstSessionOf2026OpensLate(t *testing.T) {
	lateOpen := at("2026-01-02T01:00:00Z")
	open, _, _ := Align("kr", "KRX_REGULAR", lateOpen.Add(time.Minute), 4*time.Hour)
	if !open.Equal(lateOpen) || !RegularSessionRollover("kr", at("2025-12-30T06:00:00Z"), at("2025-12-30T06:30:00Z"), lateOpen) {
		t.Fatalf("year-open bucket = %v, want %v with scheduled rollover", open, lateOpen)
	}
}
