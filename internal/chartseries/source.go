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

// Readers gives fillwire the first opportunity to serve a series. A failed
// or empty fillwire read leaves the entire window to the stored reader.
type Readers struct {
	API     chartapi.Source
	Stored  Source
	Listing ListingVenue
}

func (r Readers) ReadChart(ctx context.Context, q Request) (Result, error) {
	if r.API != nil {
		// The service can wait up to 3s for a fill. Bound the whole read
		// separately so a multi-window request leaves time for the fallback.
		apiCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		out, err := r.readFillwire(apiCtx, q)
		cancel()
		if err == nil && len(out.Bars) != 0 {
			return out, nil
		}
	}
	if r.Stored != nil {
		return r.Stored.ReadChart(ctx, q)
	}
	return Result{}, errors.New("chart series unavailable")
}

func (r Readers) readFillwire(ctx context.Context, q Request) (Result, error) {
	out := Result{Source: Fillwire}
	var venue, segment string
	switch q.Market {
	case "kr":
		venue, segment = "KRX", "KRX_REGULAR"
	case "us":
		if r.Listing == nil {
			return out, chartapi.ErrUnsupported
		}
		var err error
		venue, err = r.Listing.ReadListingVenue(ctx, q.Symbol)
		if err != nil {
			return out, err
		}
		switch venue {
		case "NASDAQ":
			venue = "NASD"
		case "NYSE", "AMEX", "NASD":
		default:
			return out, chartapi.ErrUnsupported
		}
		segment = "US_REGULAR"
	case "crypto":
		venue = "upbit"
	default:
		return out, chartapi.ErrUnsupported
	}
	interval, span := chartapi.Interval1m, 24*time.Hour
	until := q.Until.Add(time.Hour)
	if q.TF == "1d" {
		interval, span, until, segment = chartapi.Interval1d, 1000*24*time.Hour, q.Until, ""
	}
	// A bar sourced from a timestamp at or after AsOf cannot contribute to a
	// closed bucket. Daily stored rows still follow their own status.
	if q.AsOf.Before(until) {
		until = q.AsOf
	}
	var queries []chartapi.Query
	for from := q.From; from.Before(until); {
		to := from.Add(span)
		if to.After(until) {
			to = until
		}
		queries = append(queries, chartapi.Query{Market: q.Market, Venue: venue, Symbol: q.Symbol, Interval: interval, From: from, To: to})
		from = to
	}
	if len(queries) == 0 {
		return out, nil
	}
	// Try one window before scheduling the rest, so an unsupported series
	// costs one request regardless of its time span.
	responses := make([]chartapi.Response, len(queries))
	first, err := r.API.Bars(ctx, queries[len(queries)-1])
	if err != nil {
		return out, err
	}
	responses[len(queries)-1] = first
	group, batchCtx := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for i, query := range queries[:len(queries)-1] {
		if batchCtx.Err() != nil {
			break
		}
		group.Go(func() error {
			resp, err := r.API.Bars(batchCtx, query)
			responses[i] = resp
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return out, err
	}
	var rows []Row
	var coverage []Span
	for i, resp := range responses {
		query := queries[i]
		for _, b := range resp.Bars {
			if b.Time.Before(query.From) || !b.Time.Before(query.To) {
				continue
			}
			switch {
			case b.Status == chartapi.StatusConfirmed && b.Bar != nil:
				row := Row{At: b.Time, Venue: venue, Segment: segment, Open: b.Bar.Open,
					High: b.Bar.High, Low: b.Bar.Low, Close: b.Bar.Close, Volume: b.Bar.Volume}
				if prices(row) {
					rows = append(rows, row)
					if interval == chartapi.Interval1m && venue == "upbit" {
						coverage = append(coverage, Span{b.Time, b.Time.Add(time.Minute)})
					}
				}
			case b.Status == chartapi.StatusNoTrade && interval == chartapi.Interval1m && venue == "upbit":
				coverage = append(coverage, Span{b.Time, b.Time.Add(time.Minute)})
			}
		}
	}
	if interval == chartapi.Interval1d {
		out.Bars = Daily(q, rows)
	} else {
		out.Bars, _ = Aggregate(q, rows, time.Hour, coverage, time.Time{})
	}
	return out, nil
}
