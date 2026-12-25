package chartseries

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"golang.org/x/sync/errgroup"
)

type ListingVenue interface {
	ReadListingVenue(context.Context, string) (string, error)
}

// Readers gives fillwire the first opportunity to serve a series. Per venue,
// chart-api bars win when the venue answered non-empty; a venue the API could
// not serve keeps its stored bars. Only a read where every venue failed falls
// back to the stored reader as a whole.
type Readers struct {
	API     chartapi.Source
	Stored  Source
	Listing ListingVenue
}

// apiBudget bounds one whole chart-api read.
const apiBudget = 8 * time.Second

// venuePlan is one chart-api series of a read and the session_segment the
// stored reader would set on each of its bars (nil leaves Segment empty).
type venuePlan struct {
	venue   string
	session string
	segment func(at time.Time) string
}

// seriesRef identifies one chart-api series: a venue and its session.
type seriesRef struct {
	venue, session string
}

// usDayVenue maps a listing venue to the KIS day-market code fillwire serves
// for it (fillwire internal/marketminute/daymarket.go).
var usDayVenue = map[string]string{"NASD": "BAQ", "NYSE": "BAY", "AMEX": "BAA"}

// usSessionSegment labels a pre or post read's bar only when the stored
// calendar puts it in that session's window; other bars are ignored.
func usSessionSegment(venue, segment string) func(time.Time) string {
	return func(at time.Time) string {
		if storedSegment("us", venue, at) == segment {
			return segment
		}
		return ""
	}
}

func (r Readers) ReadChart(ctx context.Context, q Request) (Result, error) {
	res, err := r.readChart(ctx, q)
	if err == nil && q.Session != "" {
		res.Bars = filterSessionBars(q.Session, res.Bars)
	}
	return res, err
}

func (r Readers) readChart(ctx context.Context, q Request) (Result, error) {
	if r.API == nil {
		return r.timedStored(ctx, q)
	}
	if q.Patience > 0 && r.Stored != nil {
		return r.readPatiently(ctx, q)
	}
	// The service can wait up to 3s for a fill. Bound the whole read
	// separately so a multi-window request leaves time for the fallback.
	apiCtx, cancel := context.WithTimeout(ctx, apiBudget)
	_, waiting := observe.Start(ctx, observe.StageChartFillwire)
	read := r.readFillwire(apiCtx, q)
	waiting.End()
	cancel()
	return r.answer(read, q, func() (Result, error) { return r.timedStored(ctx, q) })
}

// storedSeriesRef maps a stored bar back to the chart-api series it belongs
// to: US pre and post bars carry their session, every other bar its venue alone.
func storedSeriesRef(b Bar) seriesRef {
	switch b.Segment {
	case "US_PRE":
		return seriesRef{venue: b.Venue, session: "pre"}
	case "US_POST":
		return seriesRef{venue: b.Venue, session: "post"}
	default:
		return seriesRef{venue: b.Venue}
	}
}

// filterSessionBars keeps only bars of the requested segment.
func filterSessionBars(session string, bars []Bar) []Bar {
	if session == "" {
		return bars
	}
	out := make([]Bar, 0, len(bars))
	for _, b := range bars {
		if b.Segment == session {
			out = append(out, b)
		}
	}
	return out
}

// filterKisDayBars keeps the KIS day-market stored bars of a US_DAY read:
// TOSS_INTEGRATED is a separate source and is never merged with KIS day bars.
func filterKisDayBars(bars []Bar) []Bar {
	out := make([]Bar, 0, len(bars))
	for _, b := range bars {
		if b.Segment == "US_DAY" && isKisDayVenue(b.Venue) {
			out = append(out, b)
		}
	}
	return out
}

func isKisDayVenue(venue string) bool {
	if venue == "KIS_DAY" {
		return true
	}
	for _, code := range usDayVenue {
		if venue == code {
			return true
		}
	}
	return false
}

// answer joins what the chart API served with the stored series it still owes.
func (r Readers) answer(read fillwireRead, q Request, storedSeries func() (Result, error)) (Result, error) {
	storedFetched := false
	var storedResult Result
	var storedErr error
	getStored := func() (Result, error) {
		if !storedFetched {
			storedFetched = true
			storedResult, storedErr = storedSeries()
			if storedErr == nil && q.Session == "US_DAY" {
				storedResult.Bars = filterKisDayBars(storedResult.Bars)
			}
		}
		return storedResult, storedErr
	}
	if read.err != nil {
		return getStored()
	}
	if read.full() && !read.completeOnly {
		return Result{Source: Fillwire, Bars: read.bars}, nil
	}
	if r.Stored == nil {
		if len(read.bars) == 0 {
			if q.Session != "" {
				return Result{Source: Fillwire}, nil
			}
			return Result{}, errors.New("chart series unavailable")
		}
		return Result{Source: Fillwire, Bars: read.bars}, nil
	}
	storedResult, err := getStored()
	if err != nil {
		if len(read.bars) == 0 {
			return Result{}, err
		}
		return Result{Source: Fillwire, Bars: read.bars}, nil
	}
	if len(read.served) == 0 {
		return storedResult, nil
	}
	if read.completeOnly {
		type slot struct {
			venue string
			at    time.Time
		}
		occupied := make(map[slot]bool, len(read.bars))
		for _, b := range read.bars {
			occupied[slot{b.Venue, b.At.UTC()}] = true
		}
		merged := read.bars
		for _, b := range storedResult.Bars {
			key := slot{b.Venue, b.At.UTC()}
			if b.Complete && !occupied[key] {
				merged = append(merged, b)
				occupied[key] = true
			}
		}
		orderBars(merged)
		return Result{Source: Fillwire, Bars: merged, Reasons: storedResult.Reasons}, nil
	}
	// A served US day series replaces the stored KIS_DAY series as a whole.
	if q.Session == "US_DAY" {
		return Result{Source: Fillwire, Bars: read.bars, Reasons: storedResult.Reasons}, nil
	}
	merged := read.bars
	for _, b := range storedResult.Bars {
		if !read.served[storedSeriesRef(b)] {
			merged = append(merged, b)
		}
	}
	orderBars(merged)
	return Result{Source: Fillwire, Bars: merged, Reasons: storedResult.Reasons}, nil
}

type storedAnswer struct {
	result Result
	err    error
}

// readPatiently reads the chart API and, once it is slow, the stored series
// beside it. Past q.Patience the stored bars are served if there are any, and the
// API read carries on to fill Result.Later.
func (r Readers) readPatiently(ctx context.Context, q Request) (Result, error) {
	// Both reads may outlive the answer, so neither is cut off with it.
	detached := context.WithoutCancel(ctx)
	apiCtx, cancel := context.WithTimeout(detached, apiBudget)
	api := make(chan fillwireRead, 1)
	go func() { api <- r.readFillwire(apiCtx, q) }()

	_, waiting := observe.Start(ctx, observe.StageChartFillwire)
	defer waiting.End()

	beside := make(chan storedAnswer, 1)
	var held *storedAnswer
	started := false
	start := func() {
		if started {
			return
		}
		started = true
		go func() {
			result, err := r.timedStored(detached, q)
			beside <- storedAnswer{result, err}
		}()
	}
	storedSeries := func() (Result, error) {
		start()
		if held == nil {
			answer := <-beside
			held = &answer
		}
		return held.result, held.err
	}

	half := time.NewTimer(q.Patience / 2)
	defer half.Stop()
	limit := time.NewTimer(q.Patience)
	defer limit.Stop()
	patient := true
	for {
		select {
		case read := <-api:
			cancel()
			waiting.End()
			return r.answer(read, q, storedSeries)
		case <-half.C:
			start()
		case <-limit.C:
			patient = false
			start()
		case answer := <-beside:
			held = &answer
		}
		if !patient && held != nil && held.err == nil && len(held.result.Bars) != 0 &&
			(q.Usable == nil || (*q.Usable)(held.result)) {
			result := held.result
			result.Later = r.later(api, cancel, held.result, q)
			return result, nil
		}
	}
}

// later waits for the API read an early stored answer left behind.
func (r Readers) later(api <-chan fillwireRead, cancel context.CancelFunc, stored Result, q Request) <-chan Result {
	out := make(chan Result, 1)
	go func() {
		defer close(out)
		defer cancel()
		read := <-api
		if read.err != nil || len(read.served) == 0 {
			return
		}
		if result, err := r.answer(read, q, func() (Result, error) { return stored, nil }); err == nil {
			out <- result
		}
	}()
	return out
}

// ReadStoredChart reads historical evidence without requesting a fill.
func (r Readers) ReadStoredChart(ctx context.Context, q Request) (Result, error) {
	return r.timedStored(ctx, q)
}

// timedStored is storedChart as a stage of its own.
func (r Readers) timedStored(ctx context.Context, q Request) (Result, error) {
	ctx, stage := observe.Start(ctx, observe.StageChartStored)
	defer stage.End()
	return r.storedChart(ctx, q)
}

func (r Readers) storedChart(ctx context.Context, q Request) (Result, error) {
	if r.Stored != nil {
		res, err := r.Stored.ReadChart(ctx, q)
		if err == nil {
			res.Bars = filterSessionBars(q.Session, res.Bars)
		}
		return res, err
	}
	return Result{}, errors.New("chart series unavailable")
}

// fillwireRead is the chart-api half of a chart read: bars the API served per
// series (venue and session), which planned series are still owed a stored
// answer, and err only when every series' read failed.
type fillwireRead struct {
	bars         []Bar
	served       map[seriesRef]bool
	missing      map[seriesRef]bool
	err          error
	completeOnly bool
}

func (r fillwireRead) full() bool { return r.err == nil && len(r.missing) == 0 }

// storedSegment returns the session_segment the stored reader's rows carry for
// a bar of venue at instant at, or "" when no stored session claims it.
func storedSegment(market, venue string, at time.Time) string {
	var candidates []string
	switch market {
	case "kr":
		prefix := "KRX_"
		if venue != "NTX" {
			candidates = append(candidates, "KRX_REGULAR")
		}
		if venue == "NTX" {
			prefix = "NXT_"
		}
		for segment := range krSegments {
			if len(segment) >= len(prefix) && segment[:len(prefix)] == prefix {
				candidates = append(candidates, segment)
			}
		}
	case "us":
		candidates = []string{"US_PRE", "US_REGULAR", "US_POST"}
	}
	for _, segment := range candidates {
		open, close := segmentBounds(market, segment, at)
		if !open.IsZero() && !at.Before(open) && at.Before(close) {
			return segment
		}
	}
	return ""
}

// usDaySegment labels day-market bars: chart-api only serves BAQ/BAY/BAA bars
// inside the calendar's listed day-market windows, which the stored reader
// labels US_DAY.
func usDaySegment(time.Time) string { return "US_DAY" }

func (r Readers) fillwirePlan(ctx context.Context, q Request) ([]venuePlan, error) {
	daily := q.TF == "1d"
	switch q.Market {
	case "kr":
		if daily {
			return []venuePlan{{venue: "KRX"}}, nil
		}
		return []venuePlan{
			{venue: "KRX", segment: func(at time.Time) string { return storedSegment("kr", "KRX", at) }},
			{venue: "NTX", segment: func(at time.Time) string { return storedSegment("kr", "NTX", at) }},
		}, nil
	case "us":
		if r.Listing == nil {
			return nil, chartapi.ErrUnsupported
		}
		venue, err := r.Listing.ReadListingVenue(ctx, q.Symbol)
		if err != nil {
			return nil, err
		}
		switch venue {
		case "NASDAQ":
			venue = "NASD"
		case "NYSE", "AMEX", "NASD":
		default:
			return nil, chartapi.ErrUnsupported
		}
		if daily {
			return []venuePlan{{venue: venue}}, nil
		}
		if q.Session != "" {
			switch q.Session {
			case "US_REGULAR":
				return []venuePlan{{venue: venue, segment: usSessionSegment(venue, "US_REGULAR")}}, nil
			case "US_PRE":
				return []venuePlan{{venue: venue, session: "pre", segment: usSessionSegment(venue, "US_PRE")}}, nil
			case "US_POST":
				return []venuePlan{{venue: venue, session: "post", segment: usSessionSegment(venue, "US_POST")}}, nil
			case "US_DAY":
				return []venuePlan{{venue: usDayVenue[venue], segment: usDaySegment}}, nil
			default:
				return nil, chartapi.ErrUnsupported
			}
		}
		plans := []venuePlan{
			{venue: venue, segment: func(at time.Time) string { return storedSegment("us", venue, at) }},
			{venue: venue, session: "pre", segment: usSessionSegment(venue, "US_PRE")},
			{venue: venue, session: "post", segment: usSessionSegment(venue, "US_POST")},
			{venue: usDayVenue[venue], segment: usDaySegment},
		}
		return plans, nil
	case "crypto":
		return []venuePlan{{venue: "upbit"}}, nil
	default:
		return nil, chartapi.ErrUnsupported
	}
}

func (r Readers) readFillwire(ctx context.Context, q Request) fillwireRead {
	read := fillwireRead{served: map[seriesRef]bool{}, missing: map[seriesRef]bool{}, completeOnly: q.CompleteOnly}
	plans, err := r.fillwirePlan(ctx, q)
	if err != nil {
		read.err = err
		return read
	}
	interval, span := chartapi.Interval1m, 24*time.Hour
	until := q.Until.Add(time.Hour)
	// step is the bar built from the source bars; 12h folds 1h bars.
	step := time.Hour
	switch q.TF {
	case "15m":
		step = 15 * time.Minute
	case "4h":
		step = 4 * time.Hour
	}
	if q.TF == "1d" {
		interval, span, until = chartapi.Interval1d, 1000*24*time.Hour, q.Until
	}
	// A bar sourced from a timestamp at or after AsOf cannot contribute to a
	// closed bucket. Daily stored rows still follow their own status.
	if q.AsOf.Before(until) {
		until = q.AsOf
	}
	type venueRead struct {
		plan    venuePlan
		queries []chartapi.Query
		resps   []chartapi.Response             // answers of 1m and 1d queries
		slots   []map[time.Time]chartapi.Answer // answers of direct queries
		errs    []error
		// unanswered marks a direct query whose failed fill left a slot open.
		unanswered []bool
		failed     bool
	}
	reads := make([]venueRead, len(plans))
	for i, plan := range plans {
		ask := func(interval chartapi.Interval, from, end time.Time, span time.Duration) {
			for from.Before(end) {
				to := from.Add(span)
				if to.After(end) {
					to = end
				}
				reads[i].queries = append(reads[i].queries, chartapi.Query{
					Market: q.Market, Venue: plan.venue, Session: plan.session, Symbol: q.Symbol,
					Interval: interval, From: from, To: to})
				from = to
			}
		}
		series := chartapi.Series{Market: q.Market, Venue: plan.venue, Symbol: q.Symbol}
		if direct, ok := chartapi.Direct(series, step); ok && interval == chartapi.Interval1m {
			// Direct bars answer only slots that ended by the end of the read,
			// which is never past AsOf, so none can show what came after it.
			open := until.UTC().Truncate(step)
			first := q.From.UTC().Add(step - time.Nanosecond).Truncate(step)
			// A slot that Until cuts and AsOf has passed is the one read from
			// its minutes, no further than the end of the read: its direct
			// bar holds prices the read does not reach (hk 10410).
			cut := q.Until.UTC().Truncate(step)
			last := cut.Add(step)
			minutes := cut.Before(q.Until) && !cut.Before(q.From) && !last.After(q.AsOf)
			if minutes {
				open = cut
			}
			ask(direct, first, open, chartapi.MaxSpan(series, step))
			if minutes {
				if until.Before(last) {
					last = until.UTC()
				}
				ask(chartapi.Interval1m, cut, last, span)
			}
		} else {
			ask(interval, q.From, until, span)
		}
		reads[i].plan = plan
		reads[i].resps = make([]chartapi.Response, len(reads[i].queries))
		reads[i].slots = make([]map[time.Time]chartapi.Answer, len(reads[i].queries))
		reads[i].errs = make([]error, len(reads[i].queries))
		reads[i].unanswered = make([]bool, len(reads[i].queries))
		read.missing[seriesRef{venue: plan.venue, session: plan.session}] = true
	}
	fetch := func(ctx context.Context, vr *venueRead, j int) {
		query := vr.queries[j]
		if !query.Interval.Direct() {
			vr.resps[j], vr.errs[j] = r.API.Bars(ctx, query)
			return
		}
		series := chartapi.Series{Market: query.Market, Venue: query.Venue, Symbol: query.Symbol}
		slots, report, err := chartapi.WindowFill(ctx, r.API, series, step, query.From, query.To)
		vr.slots[j], vr.errs[j] = slots, err
		vr.unanswered[j] = err == nil && chartapi.DirectFillError(slots, report) != nil
	}
	// Try one window per venue before scheduling the rest, so an unsupported
	// series costs one request regardless of its time span.
	pending := 0
	for i := range reads {
		vr := &reads[i]
		if len(vr.queries) == 0 {
			continue
		}
		pending++
		last := len(vr.queries) - 1
		fetch(ctx, vr, last)
		if vr.errs[last] != nil {
			vr.failed = true
			pending--
		}
	}
	if pending == 0 {
		read.err = chartapi.ErrUnavailable
		return read
	}
	group, batchCtx := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for i := range reads {
		vr := &reads[i]
		if vr.failed || len(vr.queries) == 0 {
			continue
		}
		for j := range vr.queries[:len(vr.queries)-1] {
			if batchCtx.Err() != nil {
				break
			}
			group.Go(func() error {
				fetch(batchCtx, vr, j)
				return nil
			})
		}
	}
	group.Wait()
	for i := range reads {
		for j, err := range reads[i].errs {
			if (err != nil || reads[i].unanswered[j]) && !q.CompleteOnly {
				reads[i].failed = true
				break
			}
		}
	}
	rowsBySeries := map[seriesRef][]Row{}
	directBars := map[seriesRef][]Bar{}
	coverage := map[seriesRef][]Span{}
	for i := range reads {
		vr := &reads[i]
		if vr.failed {
			continue
		}
		series := seriesRef{venue: vr.plan.venue, session: vr.plan.session}
		for j, resp := range vr.resps {
			if vr.errs[j] != nil {
				continue
			}
			query := vr.queries[j]
			if query.Interval.Direct() {
				for open := query.From; open.Before(query.To); open = open.Add(step) {
					answer, end := vr.slots[j][open], open.Add(step)
					switch answer.Outcome {
					case chartapi.Confirmed:
						b := answer.Bar
						row := Row{At: open, Venue: vr.plan.venue, Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume}
						if prices(row) && open.Before(q.Until) {
							minutes := int(step / time.Minute)
							directBars[series] = append(directBars[series], Bar{Row: row, End: end, Expected: minutes, Present: minutes, Complete: true})
						}
					case chartapi.NoTrade:
						coverage[series] = append(coverage[series], Span{open, end})
					}
				}
				continue
			}
			for _, b := range resp.Bars {
				if b.Time.Before(query.From) || !b.Time.Before(query.To) {
					continue
				}
				segment := ""
				if vr.plan.segment != nil {
					segment = vr.plan.segment(b.Time)
					if segment == "" {
						continue
					}
				}
				switch {
				case b.Status == chartapi.StatusConfirmed && b.Bar != nil:
					row := Row{At: b.Time, Venue: vr.plan.venue, Segment: segment, Open: b.Bar.Open,
						High: b.Bar.High, Low: b.Bar.Low, Close: b.Bar.Close, Volume: b.Bar.Volume}
					if prices(row) {
						rowsBySeries[series] = append(rowsBySeries[series], row)
						if interval == chartapi.Interval1m && vr.plan.venue == "upbit" {
							coverage[series] = append(coverage[series], Span{b.Time, b.Time.Add(time.Minute)})
						}
					}
				case b.Status == chartapi.StatusNoTrade && interval == chartapi.Interval1m:
					coverage[series] = append(coverage[series], Span{b.Time, b.Time.Add(time.Minute)})
				}
			}
		}
	}
	for series := range directBars {
		if _, ok := rowsBySeries[series]; !ok {
			rowsBySeries[series] = nil
		}
	}
	for series, rows := range rowsBySeries {
		var bars []Bar
		if interval == chartapi.Interval1d {
			bars = Daily(q, rows)
		} else {
			bars, _ = Aggregate(q, rows, step, coverage[series], time.Time{})
			if direct := directBars[series]; len(direct) != 0 {
				bars = append(direct, bars...)
				orderBars(bars)
				markNoTradeGaps(bars, coverage[series])
			}
			if q.TF == "12h" {
				bars = FoldCompleteHours(q, bars, coverage[series], time.Time{})
			}
		}
		if q.CompleteOnly {
			bars = slices.DeleteFunc(bars, func(b Bar) bool { return !b.Complete })
		}
		if len(bars) != 0 {
			read.bars = append(read.bars, bars...)
			read.served[series] = true
			delete(read.missing, series)
		}
	}
	orderBars(read.bars)
	return read
}
