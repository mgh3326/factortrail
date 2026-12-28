package chartseries

import (
	"context"
	"errors"
	"slices"
)

var (
	ErrStockTimeframe    = errors.New("stock chart timeframes are 1h, 4h and 1d")
	ErrStoredUnavailable = errors.New("stored bars unavailable")
)

// StockRoute maps a quiz or chart exchange to its stored market and venue.
func StockRoute(exchange string) (market, venue string) {
	switch exchange {
	case "KRX":
		return "kr", "KRX"
	case "NASDAQ":
		return "us", "NASD"
	case "NYSE", "AMEX":
		return "us", exchange
	default:
		return "", ""
	}
}

// StoredBarsUntil returns up to count complete bars in chronological order.
// The open must be in [From, Until) and the close at or before AsOf (default Until).
// The second result counts incomplete bars skipped on the way.
func StoredBarsUntil(ctx context.Context, stored Source, q Request, venue string, count int) ([]Bar, int, error) {
	days := 14 // Bound each intraday read below the reader's minute row cap.
	segment := ""
	switch q.TF {
	case "1d":
		days = min(360, 2*count+7)
	case "1h", "4h":
		segment = map[string]string{"kr": "KRX_REGULAR", "us": "US_REGULAR"}[q.Market]
	default:
		return nil, 0, ErrStockTimeframe
	}
	bars := make([]Bar, 0, count)
	since, until := q.From, q.Until
	bounded := !q.AsOf.IsZero()
	cutoff := q.AsOf
	if !bounded {
		cutoff = until
	}
	empty, skipped := 0, 0
	for window := 0; window < 32 && empty < 4 && len(bars) < count; window++ {
		from := until.AddDate(0, 0, -days)
		// A bounded quiz window must not read past the history limit.
		if bounded && from.Before(since) {
			from = since
		}
		// Read past the page boundary to close session buckets that start on
		// this page and end on the next. Assign each bar to the page of its open.
		readUntil := until.AddDate(0, 0, 1)
		if readUntil.After(cutoff) {
			readUntil = cutoff
		}
		q.From, q.Until, q.AsOf = from, readUntil, cutoff
		result, err := stored.ReadChart(ctx, q)
		if err != nil {
			return nil, 0, err
		}
		if slices.Contains(result.Reasons, "stored_unavailable") || slices.Contains(result.Reasons, "daily_unavailable") {
			return nil, 0, ErrStoredUnavailable
		}
		before := len(bars)
		for i := len(result.Bars) - 1; i >= 0 && len(bars) < count; i-- {
			b := result.Bars[i]
			if b.Venue != venue || b.Segment != segment || b.At.Before(from) || !b.At.Before(until) ||
				b.At.Before(since) || !b.End.After(b.At) || b.End.After(cutoff) {
				continue
			}
			if !b.Complete {
				skipped++
				// The next bar no longer follows a trade-free gap: this one
				// is in it.
				if len(bars) > 0 {
					bars[len(bars)-1].NoTradeGap = false
				}
				continue
			}
			bars = append(bars, b)
		}
		if len(bars) == before {
			empty++
		} else {
			empty = 0
		}
		until = from
		if !until.After(since) {
			break
		}
	}
	slices.Reverse(bars)
	return bars, skipped, nil
}
