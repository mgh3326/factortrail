package board

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"
)

const liveRSIPeriod = 14

type rsiBucket struct {
	closeAt time.Time
	close   float64
}

// MinuteBar is a stored one-minute close, identified by its listing venue.
type MinuteBar struct {
	At         time.Time
	ReceivedAt time.Time
	Venue      string
	Close      float64
}

// MinuteBarSource reads only persisted one-minute candles for a session.
type MinuteBarSource interface {
	ReadSessionMinutes(context.Context, string, string, time.Time) ([]MinuteBar, error)
}

type MinuteSession struct {
	Venue, Session string
	Start, End     time.Time
}
type MinuteSessionSource interface {
	CurrentMinuteRequestSessions(context.Context, string, string, time.Time) ([]MinuteSession, error)
}

type liveRSIValue struct {
	Venue        string
	Value        *float64
	BucketClose  *time.Time
	LastBarAt    *time.Time
	LastReceived time.Time
	Buckets      int
	Minutes      int
	Reason       string
	RequestState string
}

func calculateLiveRSI(market string, bars []MinuteBar, now time.Time) []liveRSIValue {
	byVenue := map[string]map[int64]rsiBucket{}
	minutes := map[string]map[int64]struct{}{}
	lastReceived := map[string]time.Time{}
	lastBarAt := map[string]time.Time{}
	for _, bar := range bars {
		if bar.Venue == "" || !bar.At.Before(now) || math.IsNaN(bar.Close) || math.IsInf(bar.Close, 0) {
			continue
		}
		minute := bar.At.Unix() / 60
		if bar.At.After(lastBarAt[bar.Venue]) {
			lastBarAt[bar.Venue] = bar.At
		}
		if minutes[bar.Venue] == nil {
			minutes[bar.Venue] = map[int64]struct{}{}
			byVenue[bar.Venue] = map[int64]rsiBucket{}
		}
		minutes[bar.Venue][minute] = struct{}{}
		if bar.ReceivedAt.After(lastReceived[bar.Venue]) {
			lastReceived[bar.Venue] = bar.ReceivedAt
		}
		bucketStart := bar.At.Truncate(5 * time.Minute)
		bucketEnd := bucketStart.Add(5 * time.Minute)
		if bucketEnd.After(now) {
			continue
		}
		key := bucketStart.Unix()
		old, exists := byVenue[bar.Venue][key]
		if !exists || bar.At.After(old.closeAt) {
			byVenue[bar.Venue][key] = rsiBucket{closeAt: bar.At, close: bar.Close}
		}
	}

	venues := make([]string, 0, len(byVenue))
	for venue := range byVenue {
		venues = append(venues, venue)
	}
	sort.Strings(venues)
	out := make([]liveRSIValue, 0, len(venues))
	for _, venue := range venues {
		series := make([]rsiBucket, 0, len(byVenue[venue]))
		for _, b := range byVenue[venue] {
			series = append(series, b)
		}
		sort.Slice(series, func(i, j int) bool { return series[i].closeAt.Before(series[j].closeAt) })
		lastBar := lastBarAt[venue]
		item := liveRSIValue{Venue: venue, Buckets: len(series), Minutes: len(minutes[venue]), LastReceived: lastReceived[venue], LastBarAt: &lastBar}
		if !supportedRSIVenue(market, venue) {
			item.Reason = "미지원"
			out = append(out, item)
			continue
		}
		if len(series) > 0 {
			bucketClose := series[len(series)-1].closeAt.Truncate(5 * time.Minute).Add(5 * time.Minute)
			item.BucketClose = &bucketClose
		}
		if item.Minutes == 0 {
			item.Reason = "오늘 분봉 없음"
		} else if len(series) < liveRSIPeriod+1 {
			item.Reason = "계산 대기"
		} else if value, ok := wilderRSI(series, liveRSIPeriod); ok {
			item.Value = &value
		} else {
			item.Reason = "평균 하락폭 0"
		}
		out = append(out, item)
	}
	return out
}

func supportedRSIVenue(market, venue string) bool {
	switch market {
	case "kr":
		return venue == "KRX" || venue == "NTX"
	case "us":
		return venue == "NASD" || venue == "NYSE" || venue == "AMEX"
	default:
		return false
	}
}

// wilderRSI matches ewm(alpha=1/period, min_periods=period, adjust=False)
// after the leading missing close difference is converted to a zero gain/loss.
func wilderRSI(series []rsiBucket, period int) (float64, bool) {
	if period < 1 || len(series) < period+1 {
		return 0, false
	}
	gain, loss := 0.0, 0.0
	alpha := 1.0 / float64(period)
	for i := 1; i < len(series); i++ {
		delta := series[i].close - series[i-1].close
		g, l := 0.0, 0.0
		if delta > 0 {
			g = delta
		} else if delta < 0 {
			l = -delta
		}
		gain = (1-alpha)*gain + alpha*g
		loss = (1-alpha)*loss + alpha*l
	}
	if loss == 0 {
		return 0, false
	}
	rs := gain / loss
	return 100 - 100/(1+rs), true
}

func formatRSI(value *float64) string {
	if value == nil {
		return ""
	}
	return fmt.Sprintf("%.2f", *value)
}

func formatRSITime(value *time.Time) string {
	if value == nil {
		return "-"
	}
	return date(*value)
}
