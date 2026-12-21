package getbars

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

type chartServed struct {
	daily   []DailyBar
	minutes []MinuteBar
	missing []chartKey
}

type chartKey struct {
	at    int64
	venue string
}

func (r Reader) chartRoute(ctx context.Context, req request, lo, hi time.Time) (venue, symbol string, interval chartapi.Interval, ok bool) {
	if r.Chart == nil {
		return "", "", "", false
	}
	switch {
	case req.tf == "1d":
		interval = chartapi.Interval1d
	case req.tf == "1m" && req.market == "crypto":
		if hi.Sub(lo) > 24*time.Hour {
			return "", "", "", false
		}
		interval = chartapi.Interval1m
	default:
		return "", "", "", false
	}
	switch req.market {
	case "crypto":
		return "upbit", req.normalized, interval, true
	case "kr":
		return "KRX", req.normalized, interval, true
	case "us":
		if r.Listing == nil {
			return "", "", "", false
		}
		raw, err := r.Listing.ReadListingVenue(ctx, req.normalized)
		if err != nil {
			return "", "", "", false
		}
		switch strings.ToUpper(strings.TrimSpace(raw)) {
		case "NASDAQ":
			venue = "NASD"
		case "NASD", "NYSE", "AMEX":
			venue = strings.ToUpper(strings.TrimSpace(raw))
		default:
			return "", "", "", false
		}
		return venue, req.normalized, interval, true
	default:
		return "", "", "", false
	}
}

func (r Reader) chartBars(ctx context.Context, req request, lo, hi time.Time, u *unknowns) (chartServed, bool) {
	venue, symbol, interval, ok := r.chartRoute(ctx, req, lo, hi)
	if !ok {
		return chartServed{}, false
	}
	resp, err := r.Chart.Bars(ctx, chartapi.Query{
		Market: req.market, Venue: venue, Symbol: symbol, Interval: interval, From: lo, To: hi,
	})
	if err != nil {
		u.note("chart", "unavailable")
		return chartServed{}, false
	}
	servedVenue := resp.Venue
	if servedVenue == "" {
		servedVenue = venue
	}
	var bars []chartapi.BarStatus
	seen := map[chartKey]bool{}
	out := chartServed{}
	for _, b := range resp.Bars {
		t := b.Time.UTC()
		switch b.Status {
		case chartapi.StatusConfirmed:
			if b.Bar == nil {
				continue
			}
			if t.Before(lo) || !t.Before(hi) {
				u.note("chart", "unavailable")
				return chartServed{}, false
			}
			key := chartKey{at: t.UnixNano(), venue: servedVenue}
			if seen[key] {
				u.note("chart", "unavailable")
				return chartServed{}, false
			}
			seen[key] = true
			bars = append(bars, b)
		case chartapi.StatusNotCollected:
			if t.Before(lo) || !t.Before(hi) {
				continue
			}
			out.missing = append(out.missing, chartKey{at: t.UnixNano(), venue: servedVenue})
		}
	}
	if len(bars) == 0 && len(out.missing) == 0 {
		return chartServed{}, false
	}
	order := make([]int, len(bars))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		return bars[order[i]].Time.Before(bars[order[j]].Time)
	})
	if interval == chartapi.Interval1d {
		out.daily = make([]DailyBar, 0, len(bars))
		for _, i := range order {
			b := bars[i]
			out.daily = append(out.daily, DailyBar{
				Time: b.Time.UTC(), Venue: optionalVenue(servedVenue), Source: optionalSource(b.Source),
				Open: new(b.Bar.Open), High: new(b.Bar.High), Low: new(b.Bar.Low), Close: new(b.Bar.Close),
				Volume: optionalVolume(b.Bar.Volume),
			})
		}
		return out, true
	}
	out.minutes = make([]MinuteBar, 0, len(bars))
	for _, i := range order {
		b := bars[i]
		out.minutes = append(out.minutes, MinuteBar{
			Time: b.Time.UTC(), Venue: optionalVenue(servedVenue), Source: optionalSource(b.Source),
			Open: new(b.Bar.Open), High: new(b.Bar.High), Low: new(b.Bar.Low), Close: new(b.Bar.Close),
			Volume: optionalVolume(b.Bar.Volume), SourceEventAt: b.FirstReceivedAt,
		})
	}
	return out, true
}

func optionalVenue(v string) *string {
	if v == "" {
		return nil
	}
	return new(v)
}

func optionalSource(v string) *string {
	if v == "" {
		return nil
	}
	return new(v)
}

func optionalVolume(v string) *string {
	if v == "" {
		return nil
	}
	return new(v)
}
