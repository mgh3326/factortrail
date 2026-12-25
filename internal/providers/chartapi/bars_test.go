package chartapi

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeSource answers from a map of statuses keyed by bar open. A request gets
// the statuses inside [From, To), so a missing key stays absent from the
// response, the way an unexpected slot would.
type fakeSource struct {
	statuses map[time.Time]BarStatus
	queries  []Query
	err      error
	fill     FillState
	inserted int
	again    bool // the response's Continuing
}

func (f *fakeSource) Bars(_ context.Context, q Query) (Response, error) {
	f.queries = append(f.queries, q)
	if f.err != nil {
		return Response{}, f.err
	}
	step := time.Minute
	if q.Interval == Interval1d {
		step = 24 * time.Hour
	}
	var out []BarStatus
	for t := q.From; t.Before(q.To); t = t.Add(step) {
		if bs, ok := f.statuses[t]; ok {
			out = append(out, bs)
		}
	}
	return Response{Bars: out, Fill: f.fill, Inserted: f.inserted, Continuing: f.again}, nil
}

func confirmed(t time.Time, open, high, low, closing, volume string) BarStatus {
	return BarStatus{Time: t, Status: StatusConfirmed, Bar: &Bar{Open: open, High: high, Low: low, Close: closing, Volume: volume}}
}

func status(t time.Time, s Status) BarStatus { return BarStatus{Time: t, Status: s} }

var (
	// minuteSeries has no direct bars, so every bar of it under a day is folded
	// from its minutes.
	minuteSeries = Series{Market: "crypto", Venue: "upbit", Symbol: "BTC-ETH"}
	hour0        = time.Date(2026, 3, 1, 1, 0, 0, 0, time.UTC)
)

// hourOfMinutes is 60 confirmed minutes at 100 with volume 1, then overrides.
func hourOfMinutes(overrides map[int]BarStatus) map[time.Time]BarStatus {
	m := map[time.Time]BarStatus{}
	for i := 0; i < 60; i++ {
		t := hour0.Add(time.Duration(i) * time.Minute)
		m[t] = confirmed(t, "100", "100", "100", "100", "1")
	}
	for i, bs := range overrides {
		m[hour0.Add(time.Duration(i)*time.Minute)] = bs
	}
	return m
}

func TestHourAggregatesFromMinutes(t *testing.T) {
	src := &fakeSource{statuses: hourOfMinutes(map[int]BarStatus{
		0:  confirmed(hour0, "100", "101", "99", "100.5", "1.25"),
		30: confirmed(hour0.Add(30*time.Minute), "100", "105", "98", "100", "1"),
		59: confirmed(hour0.Add(59*time.Minute), "100", "100", "100", "102", "0.75"),
	})}
	got, err := Window(context.Background(), src, minuteSeries, time.Hour, hour0, hour0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	a := got[hour0]
	if a.Outcome != Confirmed {
		t.Fatalf("outcome = %v, want confirmed", a.Outcome)
	}
	b := a.Bar
	if b.Open != "100" || b.High != "105" || b.Low != "98" || b.Close != "102" || b.Volume != "60" {
		t.Fatalf("bar = %+v, want open 100 high 105 low 98 close 102 volume 60", b)
	}
	if !b.OpenAt.Equal(hour0) || !b.CloseAt.Equal(hour0.Add(time.Hour)) {
		t.Fatalf("bar times = %v..%v", b.OpenAt, b.CloseAt)
	}
	if len(src.queries) != 1 || src.queries[0].Interval != Interval1m || !src.queries[0].To.Equal(hour0.Add(time.Hour)) {
		t.Fatalf("queries = %+v, want one 1m request for the hour", src.queries)
	}
}

func TestNotCollectedOrMissingMinuteMakesBucketIncomplete(t *testing.T) {
	cases := map[string]map[int]BarStatus{
		"not_collected": {10: status(hour0.Add(10*time.Minute), StatusNotCollected)},
		"forming":       {10: status(hour0.Add(10*time.Minute), StatusForming)},
	}
	for name, overrides := range cases {
		src := &fakeSource{statuses: hourOfMinutes(overrides)}
		got, err := Window(context.Background(), src, minuteSeries, time.Hour, hour0, hour0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if got[hour0].Outcome != Incomplete {
			t.Errorf("%s minute: outcome = %v, want incomplete", name, got[hour0].Outcome)
		}
	}
	// A minute the response does not carry at all.
	m := hourOfMinutes(nil)
	delete(m, hour0.Add(20*time.Minute))
	src := &fakeSource{statuses: m}
	got, err := Window(context.Background(), src, minuteSeries, time.Hour, hour0, hour0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got[hour0].Outcome != Incomplete {
		t.Errorf("absent minute: outcome = %v, want incomplete", got[hour0].Outcome)
	}
}

func TestNoTradeMinutesCountAsPresentWithNoTrade(t *testing.T) {
	// 59 no_trade minutes and one trade: the bucket is the one trade.
	m := map[time.Time]BarStatus{}
	for i := 0; i < 60; i++ {
		t := hour0.Add(time.Duration(i) * time.Minute)
		if i == 5 {
			m[t] = confirmed(t, "7", "8", "6", "7.5", "2")
		} else {
			m[t] = status(t, StatusNoTrade)
		}
	}
	src := &fakeSource{statuses: m}
	got, err := Window(context.Background(), src, minuteSeries, time.Hour, hour0, hour0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	b := got[hour0]
	if b.Outcome != Confirmed || b.Bar.Open != "7" || b.Bar.High != "8" || b.Bar.Low != "6" || b.Bar.Close != "7.5" || b.Bar.Volume != "2" {
		t.Fatalf("answer = %+v, want the single trade's bar", b)
	}

	// Every minute no_trade: the bucket has no prices and is not incomplete.
	all := map[time.Time]BarStatus{}
	for i := 0; i < 60; i++ {
		t := hour0.Add(time.Duration(i) * time.Minute)
		all[t] = status(t, StatusNoTrade)
	}
	src = &fakeSource{statuses: all}
	got, err = Window(context.Background(), src, minuteSeries, time.Hour, hour0, hour0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got[hour0].Outcome != NoTrade {
		t.Fatalf("all no_trade: outcome = %v, want no_trade", got[hour0].Outcome)
	}
}

func TestDayBarIsReadDirectly(t *testing.T) {
	day := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	src := &fakeSource{statuses: map[time.Time]BarStatus{
		day:                  confirmed(day, "10", "12", "9", "11", "100"),
		day.AddDate(0, 0, 1): status(day.AddDate(0, 0, 1), StatusNotCollected),
		day.AddDate(0, 0, 2): status(day.AddDate(0, 0, 2), StatusNoTrade),
	}}
	got, err := Window(context.Background(), src, minuteSeries, 24*time.Hour, day, day.AddDate(0, 0, 3))
	if err != nil {
		t.Fatal(err)
	}
	if a := got[day]; a.Outcome != Confirmed || a.Bar.High != "12" || a.Bar.Volume != "100" {
		t.Fatalf("day = %+v", a)
	}
	if got[day.AddDate(0, 0, 1)].Outcome != Incomplete || got[day.AddDate(0, 0, 2)].Outcome != NoTrade {
		t.Fatalf("day 2 = %+v, day 3 = %+v", got[day.AddDate(0, 0, 1)], got[day.AddDate(0, 0, 2)])
	}
	if src.queries[0].Interval != Interval1d {
		t.Fatalf("interval = %q, want 1d", src.queries[0].Interval)
	}
}

func TestWindowRefusesMisalignedAndOversizedRanges(t *testing.T) {
	src := &fakeSource{}
	if _, err := Window(context.Background(), src, minuteSeries, time.Hour, hour0.Add(time.Minute), hour0.Add(2*time.Hour)); !errors.Is(err, ErrInvalid) {
		t.Errorf("misaligned from: err = %v", err)
	}
	if _, err := Window(context.Background(), src, minuteSeries, time.Hour, hour0, hour0.Add(25*time.Hour)); !errors.Is(err, ErrInvalid) {
		t.Errorf("25h of 1m bars: err = %v, want ErrInvalid (one request is at most a day of minutes)", err)
	}
	if len(src.queries) != 0 {
		t.Errorf("refused ranges still sent requests: %+v", src.queries)
	}
}

func TestOpensBatchBucketsIntoFewRequests(t *testing.T) {
	src := &fakeSource{statuses: map[time.Time]BarStatus{}}
	for i := 0; i < 60; i++ {
		t := hour0.Add(time.Duration(i) * time.Minute)
		src.statuses[t] = confirmed(t, "1", "1", "1", "1", "1")
	}
	far := hour0.AddDate(0, 0, 2)
	for i := 0; i < 60; i++ {
		t := far.Add(time.Duration(i) * time.Minute)
		src.statuses[t] = confirmed(t, "1", "1", "1", "1", "1")
	}
	opens := []time.Time{hour0, hour0.Add(time.Hour), far}
	got := Opens(context.Background(), src, minuteSeries, time.Hour, opens)
	if len(src.queries) != 2 {
		t.Fatalf("requests = %d, want 2 (one for the near buckets, one for the far one)", len(src.queries))
	}
	for _, o := range opens {
		if got[o].Err != nil {
			t.Errorf("open %v: err %v", o, got[o].Err)
		}
	}
	if got[hour0].Outcome != Confirmed || got[hour0.Add(time.Hour)].Outcome != Incomplete {
		t.Errorf("answers = %+v", got)
	}
}

func TestOpensAnswerFailedReadsWithTheError(t *testing.T) {
	src := &fakeSource{err: ErrUnavailable}
	got := Opens(context.Background(), src, minuteSeries, time.Hour, []time.Time{hour0})
	if !errors.Is(got[hour0].Err, ErrUnavailable) {
		t.Fatalf("answer = %+v, want the read error", got[hour0])
	}
}

func TestWalkReturnsClosedBarsOldestFirstAndCountsIncompleteOnes(t *testing.T) {
	// Buckets 0h..4h are closed at cutoff 5h. The 1h bucket has a not_collected
	// minute; the 3h bucket is all no_trade. The walk asks for 3 bars: 4h, 2h
	// and 0h. The 1h bucket is incomplete and newer than the oldest bar
	// returned, so it counts; the 3h bucket is quiet and does not.
	m := map[time.Time]BarStatus{}
	for i := 0; i < 5*60; i++ {
		t := hour0.Add(time.Duration(i) * time.Minute)
		switch {
		case i == 60+10:
			m[t] = status(t, StatusNotCollected)
		case i >= 180 && i < 240:
			m[t] = status(t, StatusNoTrade)
		default:
			m[t] = confirmed(t, "1", "2", "0.5", "1.5", "1")
		}
	}
	src := &fakeSource{statuses: m}
	cutoff := hour0.Add(5 * time.Hour)
	bars, unknown, err := Walk(context.Background(), src, minuteSeries, time.Hour, cutoff, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(bars) != 3 {
		t.Fatalf("bars = %d, want 3", len(bars))
	}
	wantOpens := []time.Time{hour0, hour0.Add(2 * time.Hour), hour0.Add(4 * time.Hour)}
	for i, b := range bars {
		if !b.OpenAt.Equal(wantOpens[i]) || !b.CloseAt.Equal(wantOpens[i].Add(time.Hour)) {
			t.Errorf("bar %d = %v..%v, want open %v", i, b.OpenAt, b.CloseAt, wantOpens[i])
		}
	}
	if unknown != 1 {
		t.Errorf("unknown = %d, want 1", unknown)
	}
}

func TestFoldSumsVolumesExactly(t *testing.T) {
	m := map[time.Time]BarStatus{
		hour0:                  confirmed(hour0, "1", "1", "1", "1", "0.1"),
		hour0.Add(time.Minute): confirmed(hour0.Add(time.Minute), "1", "1", "1", "1", "0.2"),
	}
	a := fold(hour0, 2*time.Minute, func(t time.Time) (BarStatus, bool) { bs, ok := m[t]; return bs, ok })
	if a.Outcome != Confirmed || a.Bar.Volume != "0.3" {
		t.Fatalf("volume = %+v, want 0.3 exactly", a)
	}
}

// fourHourDay fills every minute of the 24h before end as confirmed, so the
// six 4h buckets of one Walk window are complete.
func fourHourDay(end time.Time, overrides map[time.Time]BarStatus) map[time.Time]BarStatus {
	m := map[time.Time]BarStatus{}
	for t := end.Add(-24 * time.Hour); t.Before(end); t = t.Add(time.Minute) {
		m[t] = confirmed(t, "100", "100", "100", "100", "1")
	}
	for t, bs := range overrides {
		m[t] = bs
	}
	return m
}

func fillFourHourBucket(m map[time.Time]BarStatus, open time.Time) {
	for t := open; t.Before(open.Add(4 * time.Hour)); t = t.Add(time.Minute) {
		m[t] = confirmed(t, "1", "1", "1", "1", "1")
	}
}

func TestWalkFillStateAndIncompleteBucketTable(t *testing.T) {
	cutoff := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	incompleteMinute := cutoff.Add(-4*time.Hour + 10*time.Minute)
	for _, tc := range []struct {
		name string
		fill FillState
		bad  bool
	}{
		{"none", FillNone, false},
		{"skipped", FillSkipped, false},
		{"ok", FillOK, false},
		{"partial", FillPartial, false},
		{"timeout", FillTimeout, true},
		{"rate_limited", FillRateLimited, true},
		{"busy", FillBusy, true},
		{"error", FillErrorState, true},
		{"unavailable", FillUnavailable, true},
		{"empty", "", false},
		{"unknown", FillState("mystery"), false},
	} {
		t.Run(tc.name+"/complete", func(t *testing.T) {
			m := fourHourDay(cutoff, nil)
			for at, bs := range fourHourDay(cutoff.Add(-24*time.Hour), nil) {
				m[at] = bs
			}
			src := &fakeSource{statuses: m, fill: tc.fill}
			bars, unknown, err := Walk(context.Background(), src, minuteSeries, 4*time.Hour, cutoff, 7)
			if err != nil {
				t.Fatalf("complete window with fill %q: %v", tc.fill, err)
			}
			if len(bars) != 7 || unknown != 0 {
				t.Fatalf("bars = %d, unknown = %d, want 7 and 0", len(bars), unknown)
			}
			if len(src.queries) != 2 {
				t.Fatalf("requests = %d, want 2", len(src.queries))
			}
		})
		t.Run(tc.name+"/incomplete", func(t *testing.T) {
			src := &fakeSource{
				statuses: fourHourDay(cutoff, map[time.Time]BarStatus{
					incompleteMinute: status(incompleteMinute, StatusNotCollected),
				}),
				fill: tc.fill,
			}
			bars, unknown, err := Walk(context.Background(), src, minuteSeries, 4*time.Hour, cutoff, 8)
			if tc.bad {
				if !errors.Is(err, ErrUnavailable) {
					t.Fatalf("err = %v, want ErrUnavailable", err)
				}
				var fe *FillError
				if !errors.As(err, &fe) || fe.State != tc.fill || !strings.Contains(err.Error(), string(tc.fill)) {
					t.Fatalf("err = %v, want a FillError naming %q", err, tc.fill)
				}
				if len(src.queries) != 1 {
					t.Fatalf("requests = %d, want 1", len(src.queries))
				}
				return
			}
			if err != nil {
				t.Fatalf("incomplete window with fill %q: %v", tc.fill, err)
			}
			if len(bars) != 5 || unknown != 1 {
				t.Fatalf("bars = %d, unknown = %d, want 5 and 1", len(bars), unknown)
			}
			if len(src.queries) != 4 {
				t.Fatalf("requests = %d, want 4", len(src.queries))
			}
		})
	}
}

// bucketKind is how one 4h bucket answers in a walk test: every minute
// confirmed, one minute not collected (so the bucket is incomplete), or every
// minute no_trade.
type bucketKind int

const (
	bucketConfirmed bucketKind = iota
	bucketIncomplete
	bucketNoTrade
)

// walkBuckets answers the 4h buckets 4h to 96h before cutoff. A bucket is
// confirmed unless kinds sets another state for its hours before cutoff.
func walkBuckets(cutoff time.Time, kinds map[int]bucketKind) map[time.Time]BarStatus {
	m := map[time.Time]BarStatus{}
	for h := 4; h <= 96; h += 4 {
		open := cutoff.Add(-time.Duration(h) * time.Hour)
		for t := open; t.Before(open.Add(4 * time.Hour)); t = t.Add(time.Minute) {
			switch {
			case kinds[h] == bucketNoTrade:
				m[t] = status(t, StatusNoTrade)
			case kinds[h] == bucketIncomplete && t.Equal(open.Add(10*time.Minute)):
				m[t] = status(t, StatusNotCollected)
			default:
				m[t] = confirmed(t, "1", "1", "1", "1", "1")
			}
		}
	}
	return m
}

// TestWalkFailedFillAnswersWhenNeededBarsAreComplete covers the three rows of
// the fill-failure table in Walk: a failed fill with an incomplete bucket
// still answers when the bars it needs are complete, and fails otherwise.
func TestWalkFailedFillAnswersWhenNeededBarsAreComplete(t *testing.T) {
	cutoff := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name         string
		count        int
		kinds        map[int]bucketKind
		wantErr      bool
		wantHours    []int // oldest first, when no error
		wantRequests int
	}{
		{
			name:         "one window: every incomplete bucket is older than the count-th bar",
			count:        3,
			kinds:        map[int]bucketKind{20: bucketIncomplete},
			wantHours:    []int{12, 8, 4},
			wantRequests: 1,
		},
		{
			name:         "one window: an incomplete bucket is newer than the count-th bar",
			count:        3,
			kinds:        map[int]bucketKind{8: bucketIncomplete},
			wantErr:      true,
			wantRequests: 1,
		},
		{
			name:         "one window: fewer than count bars",
			count:        6,
			kinds:        map[int]bucketKind{20: bucketIncomplete},
			wantErr:      true,
			wantRequests: 1,
		},
		{
			name:  "two windows: the count is reached in the older window, incomplete older than the count-th bar",
			count: 3,
			kinds: map[int]bucketKind{
				12: bucketNoTrade, 16: bucketNoTrade, 20: bucketNoTrade, 24: bucketNoTrade,
				44: bucketIncomplete,
			},
			wantHours:    []int{28, 8, 4},
			wantRequests: 2,
		},
		{
			name:  "two windows: an incomplete bucket newer than the count-th bar",
			count: 3,
			kinds: map[int]bucketKind{
				12: bucketNoTrade, 16: bucketNoTrade, 20: bucketNoTrade, 24: bucketNoTrade,
				28: bucketIncomplete,
			},
			wantErr:      true,
			wantRequests: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeSource{statuses: walkBuckets(cutoff, tc.kinds), fill: FillTimeout}
			bars, unknown, err := Walk(context.Background(), src, minuteSeries, 4*time.Hour, cutoff, tc.count)
			if len(src.queries) != tc.wantRequests {
				t.Fatalf("requests = %d, want %d", len(src.queries), tc.wantRequests)
			}
			if tc.wantErr {
				var fe *FillError
				if !errors.As(err, &fe) || fe.State != FillTimeout || !errors.Is(err, ErrUnavailable) {
					t.Fatalf("err = %v, want a FillError for %q", err, FillTimeout)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v, want the bars", err)
			}
			if len(bars) != len(tc.wantHours) {
				t.Fatalf("bars = %d, want %d", len(bars), len(tc.wantHours))
			}
			for i, h := range tc.wantHours {
				if want := cutoff.Add(-time.Duration(h) * time.Hour); !bars[i].OpenAt.Equal(want) {
					t.Errorf("bar %d opens %v, want %v", i, bars[i].OpenAt, want)
				}
			}
			if unknown != 0 {
				t.Errorf("unknown = %d, want 0: the incomplete bucket is older than every returned bar", unknown)
			}
		})
	}
}

func TestWalkStopsAfterThreeWindowsWithoutConfirmedBar(t *testing.T) {
	cutoff := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)

	t.Run("bars only in the newest window", func(t *testing.T) {
		m := map[time.Time]BarStatus{}
		fillFourHourBucket(m, cutoff.Add(-4*time.Hour))
		src := &fakeSource{statuses: m}
		bars, _, err := Walk(context.Background(), src, minuteSeries, 4*time.Hour, cutoff, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(bars) != 1 || !bars[0].OpenAt.Equal(cutoff.Add(-4*time.Hour)) {
			t.Fatalf("bars = %+v, want the newest bucket", bars)
		}
		if len(src.queries) != 4 {
			t.Fatalf("requests = %d, want 4", len(src.queries))
		}
	})

	t.Run("no bars", func(t *testing.T) {
		src := &fakeSource{}
		bars, _, err := Walk(context.Background(), src, minuteSeries, 4*time.Hour, cutoff, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(bars) != 0 {
			t.Fatalf("bars = %+v, want none", bars)
		}
		if len(src.queries) != 3 {
			t.Fatalf("requests = %d, want 3", len(src.queries))
		}
	})

	t.Run("gap of two empty windows", func(t *testing.T) {
		m := map[time.Time]BarStatus{}
		fillFourHourBucket(m, cutoff.Add(-4*time.Hour))
		// Window 4 covers [cutoff-96h, cutoff-72h); its newest bucket opens at cutoff-76h.
		fillFourHourBucket(m, cutoff.Add(-76*time.Hour))
		src := &fakeSource{statuses: m}
		bars, _, err := Walk(context.Background(), src, minuteSeries, 4*time.Hour, cutoff, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(bars) != 2 || !bars[0].OpenAt.Equal(cutoff.Add(-76*time.Hour)) || !bars[1].OpenAt.Equal(cutoff.Add(-4*time.Hour)) {
			t.Fatalf("bars = %+v, want both sides of the gap", bars)
		}
		if len(src.queries) != 4 {
			t.Fatalf("requests = %d, want 4", len(src.queries))
		}
	})
}

// blockingSource answers an ended context with ErrUnavailable, as Client.Bars
// does for every failed request.
type blockingSource struct{ release chan struct{} }

func (b *blockingSource) Bars(ctx context.Context, _ Query) (Response, error) {
	select {
	case <-ctx.Done():
		return Response{}, ErrUnavailable
	case <-b.release:
		return Response{}, errors.New("released")
	}
}

func TestWalkReturnsTheCallerContextErrorWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	src := &blockingSource{release: make(chan struct{})}
	t.Cleanup(func() { close(src.release) })
	_, _, err := Walk(ctx, src, minuteSeries, time.Hour, hour0.Add(5*time.Hour), 1)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v: a cancelled caller is not an unavailable chart API", err)
	}
}

func TestWalkReturnsTheCallerContextErrorWhenDeadlinePassed(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	src := &blockingSource{release: make(chan struct{})}
	t.Cleanup(func() { close(src.release) })
	_, _, err := Walk(ctx, src, minuteSeries, time.Hour, hour0.Add(5*time.Hour), 1)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v: a caller whose deadline passed is not an unavailable chart API", err)
	}
}

func TestWalkEndsAtTheTimeLimit(t *testing.T) {
	oldLimit := walkLimit
	walkLimit = 20 * time.Millisecond
	t.Cleanup(func() { walkLimit = oldLimit })
	src := &blockingSource{release: make(chan struct{})}
	t.Cleanup(func() { close(src.release) })
	start := time.Now()
	_, _, err := Walk(context.Background(), src, minuteSeries, time.Hour, hour0.Add(5*time.Hour), 1)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Walk took %s with a 20ms limit", elapsed)
	}
}

// WindowFill reports what the fill of the read came to, for a folded and for a
// daily read, and nothing for a read that failed.
func TestWindowFillReportsTheFill(t *testing.T) {
	day := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		step time.Duration
		from time.Time
	}{{"minutes", time.Hour, hour0}, {"daily", 24 * time.Hour, day}} {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeSource{fill: FillPartial, inserted: 3, again: true}
			out, report, err := WindowFill(context.Background(), src, minuteSeries, tc.step, tc.from, tc.from.Add(tc.step))
			if err != nil || len(out) != 1 || report != (FillReport{State: FillPartial, Inserted: 3, Continuing: true}) {
				t.Fatalf("out = %v, report = %+v, err = %v", out, report, err)
			}
			src.err = ErrUnavailable
			if _, report, err := WindowFill(context.Background(), src, minuteSeries, tc.step, tc.from, tc.from.Add(tc.step)); err == nil || report != (FillReport{}) {
				t.Fatalf("failed read: report = %+v, err = %v", report, err)
			}
		})
	}
}

// An incomplete bucket before since is outside the window the caller asked for,
// so it is neither read nor counted.
func TestWalkSinceReadsNothingBeforeSince(t *testing.T) {
	m := map[time.Time]BarStatus{}
	for i := 0; i < 5*60; i++ {
		t := hour0.Add(time.Duration(i) * time.Minute)
		if i == 60+10 {
			m[t] = status(t, StatusNotCollected)
		} else {
			m[t] = confirmed(t, "1", "2", "0.5", "1.5", "1")
		}
	}
	cutoff, since := hour0.Add(5*time.Hour), hour0.Add(2*time.Hour)
	src := &fakeSource{statuses: m}
	bars, unknown, err := WalkSince(context.Background(), src, minuteSeries, time.Hour, since, cutoff, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(bars) != 3 || !bars[0].OpenAt.Equal(since) || unknown != 0 {
		t.Fatalf("bars = %+v, unknown = %d", bars, unknown)
	}
	if len(src.queries) != 1 {
		t.Errorf("the walk read %d windows, want the one that reaches since", len(src.queries))
	}
}

// A bar is flagged only when every slot since the one before it had no trade,
// also across the walk's windows.
func TestWalkAndRangeFlagTradeFreeGaps(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	at := func(i int) time.Time { return start.Add(time.Duration(i) * time.Minute) }
	m := map[time.Time]BarStatus{}
	for i := range 3 * 1440 {
		m[at(i)] = status(at(i), StatusNoTrade)
	}
	quarter := func(q int) {
		for i := range 15 {
			m[at(q*15+i)] = confirmed(at(q*15+i), "1", "2", "0.5", "1.5", "1")
		}
	}
	// Quarters 0, 2 and 3 traded; 1 had no trade. Quarter 100 is in the next
	// day's window, and quarter 102 follows a slot that was not collected.
	for _, q := range []int{0, 2, 3, 100, 102} {
		quarter(q)
	}
	m[at(101*15)] = status(at(101*15), StatusNotCollected)
	want := []bool{false, true, false, true, false}
	check := func(name string, bars []Bucket, err error) {
		t.Helper()
		if err != nil || len(bars) != len(want) {
			t.Fatalf("%s: %d bars, %v", name, len(bars), err)
		}
		for i, b := range bars {
			if b.NoTradeGap != want[i] {
				t.Errorf("%s: bar %d at %s flagged %v", name, i, b.OpenAt, b.NoTradeGap)
			}
		}
	}
	src := &fakeSource{statuses: m}
	bars, _, err := Walk(context.Background(), src, minuteSeries, 15*time.Minute, at(103*15), 10)
	check("walk", bars, err)
	if len(src.queries) < 2 {
		t.Fatalf("one window: %d requests", len(src.queries))
	}
	// Range reads one request and judges nothing: a failed fill does not end it.
	short := map[time.Time]BarStatus{}
	for k, v := range m {
		short[k] = v
	}
	bars, _, err = Range(context.Background(), &fakeSource{statuses: short, fill: FillTimeout}, minuteSeries, 15*time.Minute, at(0), at(96*15))
	if err != nil || len(bars) != 3 || bars[0].NoTradeGap || !bars[1].NoTradeGap || bars[2].NoTradeGap {
		t.Fatalf("range: %+v, %v", bars, err)
	}
}
