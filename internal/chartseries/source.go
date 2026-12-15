package chartseries

import (
	"context"
	"errors"
	"time"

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

// venuePlan is one chart-api venue of a read and the session_segment the
// stored reader would set on each of its bars (nil leaves Segment empty).
type venuePlan struct {
	venue   string
	segment func(at time.Time) string
}

// usDayVenue maps a listing venue to the KIS day-market code fillwire serves
// for it (fillwire internal/marketminute/daymarket.go).
var usDayVenue = map[string]string{"NASD": "BAQ", "NYSE": "BAY", "AMEX": "BAA"}

// usPrePostVenues is the switch point for hk 8994: once fillwire serves US
// premarket/aftermarket minutes, return the venue codes carrying them for the
// listing here and the read starts asking for them with no other change.
func usPrePostVenues(listing string) []string { return nil }

func (r Readers) ReadChart(ctx context.Context, q Request) (Result, error) {
	if r.API == nil {
		return r.storedChart(ctx, q)
	}
	// The service can wait up to 3s for a fill. Bound the whole read
	// separately so a multi-window request leaves time for the fallback.
	apiCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	read := r.readFillwire(apiCtx, q)
	cancel()
	if read.err != nil {
		return r.storedChart(ctx, q)
	}
	if read.full() {
		return Result{Source: Fillwire, Bars: read.bars}, nil
	}
	if r.Stored == nil {
		if len(read.bars) == 0 {
			return Result{}, errors.New("chart series unavailable")
		}
		return Result{Source: Fillwire, Bars: read.bars}, nil
	}
	stored, err := r.Stored.ReadChart(ctx, q)
	if err != nil {
		if len(read.bars) == 0 {
			return Result{}, err
		}
		return Result{Source: Fillwire, Bars: read.bars}, nil
	}
	if len(read.served) == 0 {
		return stored, nil
	}
	merged := read.bars
	for _, b := range stored.Bars {
		if !read.served[b.Venue] {
			merged = append(merged, b)
		}
	}
	orderBars(merged)
	return Result{Source: Fillwire, Bars: merged, Reasons: stored.Reasons}, nil
}

func (r Readers) storedChart(ctx context.Context, q Request) (Result, error) {
	if r.Stored != nil {
		return r.Stored.ReadChart(ctx, q)
	}
	return Result{}, errors.New("chart series unavailable")
}

// fillwireRead is the chart-api half of a chart read: bars the API served per
// venue, which planned venues are still owed a stored answer, and err only
// when every venue's read failed.
type fillwireRead struct {
	bars    []Bar
	served  map[string]bool
	missing map[string]bool
	err     error
}

func (r fillwireRead) full() bool { return r.err == nil && len(r.missing) == 0 }

// storedSegment returns the session_segment the stored reader's rows carry for
// a bar of venue at instant at, or "" when no stored session claims it.
func storedSegment(market, venue string, at time.Time) string {
	var candidates []string
	switch market {
	case "kr":
		prefix := "KRX_"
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
		plans := []venuePlan{
			{venue: venue, segment: func(at time.Time) string { return storedSegment("us", venue, at) }},
			{venue: usDayVenue[venue], segment: usDaySegment},
		}
		for _, extra := range usPrePostVenues(venue) {
			plans = append(plans, venuePlan{venue: extra,
				segment: func(at time.Time) string { return storedSegment("us", extra, at) }})
		}
		return plans, nil
	case "crypto":
		return []venuePlan{{venue: "upbit"}}, nil
	default:
		return nil, chartapi.ErrUnsupported
	}
}

func (r Readers) readFillwire(ctx context.Context, q Request) fillwireRead {
	read := fillwireRead{served: map[string]bool{}, missing: map[string]bool{}}
	plans, err := r.fillwirePlan(ctx, q)
	if err != nil {
		read.err = err
		return read
	}
	interval, span := chartapi.Interval1m, 24*time.Hour
	until := q.Until.Add(time.Hour)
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
		resps   []chartapi.Response
		errs    []error
		failed  bool
	}
	reads := make([]venueRead, len(plans))
	for i, plan := range plans {
		for from := q.From; from.Before(until); {
			to := from.Add(span)
			if to.After(until) {
				to = until
			}
			reads[i].queries = append(reads[i].queries, chartapi.Query{
				Market: q.Market, Venue: plan.venue, Symbol: q.Symbol, Interval: interval, From: from, To: to})
			from = to
		}
		reads[i].plan = plan
		reads[i].resps = make([]chartapi.Response, len(reads[i].queries))
		reads[i].errs = make([]error, len(reads[i].queries))
		read.missing[plan.venue] = true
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
		resp, err := r.API.Bars(ctx, vr.queries[last])
		if err != nil {
			vr.failed = true
			pending--
			continue
		}
		vr.resps[last] = resp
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
				vr.resps[j], vr.errs[j] = r.API.Bars(batchCtx, vr.queries[j])
				return nil
			})
		}
	}
	group.Wait()
	for i := range reads {
		for _, err := range reads[i].errs {
			if err != nil {
				reads[i].failed = true
				break
			}
		}
	}
	rowsByVenue := map[string][]Row{}
	coverage := map[string][]Span{}
	for i := range reads {
		vr := &reads[i]
		if vr.failed {
			continue
		}
		for j, resp := range vr.resps {
			query := vr.queries[j]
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
						rowsByVenue[vr.plan.venue] = append(rowsByVenue[vr.plan.venue], row)
						if interval == chartapi.Interval1m && vr.plan.venue == "upbit" {
							coverage[vr.plan.venue] = append(coverage[vr.plan.venue], Span{b.Time, b.Time.Add(time.Minute)})
						}
					}
				case b.Status == chartapi.StatusNoTrade && interval == chartapi.Interval1m && vr.plan.venue == "upbit":
					coverage[vr.plan.venue] = append(coverage[vr.plan.venue], Span{b.Time, b.Time.Add(time.Minute)})
				}
			}
		}
	}
	for venue, rows := range rowsByVenue {
		var bars []Bar
		if interval == chartapi.Interval1d {
			bars = Daily(q, rows)
		} else {
			step := time.Hour
			if q.TF == "4h" {
				step = 4 * time.Hour
			}
			bars, _ = Aggregate(q, rows, step, coverage[venue], time.Time{})
			if q.TF == "12h" {
				bars = FoldCompleteHours(q, bars)
			}
		}
		if len(bars) != 0 {
			read.bars = append(read.bars, bars...)
			read.served[venue] = true
			delete(read.missing, venue)
		}
	}
	orderBars(read.bars)
	return read
}
