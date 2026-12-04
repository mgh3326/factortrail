package board

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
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
	Session    string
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

type latestRSIValue struct {
	Venue, Session, Timeframe, Source string
	Value                             *float64
	Count                             int
	LastBarAt                         *time.Time
	Reason                            string
}

type latestRSIKey struct{ venue, session string }

func normalizeLatestRSIKey(market, venue, session string) latestRSIKey {
	if market == "kr" && venue == "NXT" {
		venue = "NTX"
	}
	if market == "us" && session == "US_DAY" {
		session = "US_REGULAR"
	}
	return latestRSIKey{venue: venue, session: session}
}

func latestRSISessionDate(market string, at time.Time) string {
	switch market {
	case "kr":
		return at.In(kst).Format("2006-01-02")
	case "us":
		local := at.In(etLoc)
		if local.Hour() >= 20 {
			local = local.AddDate(0, 0, 1)
		}
		return local.Format("2006-01-02")
	default:
		return ""
	}
}

func latestRSIBarInSession(market string, at, start, end, now time.Time) bool {
	if !start.IsZero() && !end.IsZero() {
		return !at.Before(start) && !at.Add(time.Minute).After(end)
	}
	return latestRSISessionDate(market, at) == latestRSISessionDate(market, now)
}

// calculateLatestRSI combines the endpoint's returned bars with stored bars,
// keeping each venue/session series independent. A returned bar replaces the
// stored copy for the same minute.
func calculateLatestRSI(market string, results []latestPriceResult, stored []MinuteBar, now time.Time) []latestRSIValue {
	minuteBars := map[latestRSIKey]map[int64]MinuteBar{}
	sources := map[latestRSIKey]map[string]bool{}
	keys := map[latestRSIKey]bool{}
	for _, item := range results {
		key := normalizeLatestRSIKey(market, item.Key.Venue, item.Key.Session)
		if key.venue == "" || key.session == "" {
			continue
		}
		if item.Result == nil {
			keys[key] = true
			continue
		}
		resultKey := normalizeLatestRSIKey(market, item.Result.Key.Venue, item.Result.Key.Session)
		if resultKey.venue == "" || resultKey.session == "" {
			resultKey = key
		}
		keys[resultKey] = true
		for _, point := range item.Result.Bars {
			pointKey := normalizeLatestRSIKey(market, point.Venue, point.Session)
			if pointKey != resultKey || point.MarketTime.IsZero() || point.MarketTime.Add(time.Minute).After(now) ||
				!latestRSIBarInSession(market, point.MarketTime, item.Start, item.End, now) {
				continue
			}
			closeValue, err := strconv.ParseFloat(rawPrice(point.Close), 64)
			if err != nil || math.IsNaN(closeValue) || math.IsInf(closeValue, 0) {
				continue
			}
			if minuteBars[resultKey] == nil {
				minuteBars[resultKey] = map[int64]MinuteBar{}
				sources[resultKey] = map[string]bool{}
			}
			minute := point.MarketTime.Truncate(time.Minute)
			minuteBars[resultKey][minute.Unix()] = MinuteBar{At: minute, ReceivedAt: point.FirstReceivedAt, Venue: resultKey.venue, Session: resultKey.session, Close: closeValue}
			if point.Source != "" {
				sources[resultKey][point.Source] = true
			}
		}
	}
	for _, bar := range stored {
		key := normalizeLatestRSIKey(market, bar.Venue, bar.Session)
		if !keys[key] || bar.At.IsZero() || bar.At.Add(time.Minute).After(now) ||
			!latestRSIBarInSession(market, bar.At, time.Time{}, time.Time{}, now) || math.IsNaN(bar.Close) || math.IsInf(bar.Close, 0) {
			continue
		}
		if minuteBars[key] == nil {
			minuteBars[key] = map[int64]MinuteBar{}
			sources[key] = map[string]bool{}
		}
		minute := bar.At.Truncate(time.Minute)
		if _, returned := minuteBars[key][minute.Unix()]; !returned {
			minuteBars[key][minute.Unix()] = bar
			sources[key]["저장 분봉"] = true
		}
	}

	ordered := make([]latestRSIKey, 0, len(keys))
	for key := range keys {
		ordered = append(ordered, key)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].venue == ordered[j].venue {
			return ordered[i].session < ordered[j].session
		}
		return ordered[i].venue < ordered[j].venue
	})
	out := make([]latestRSIValue, 0, len(ordered)*2)
	for _, key := range ordered {
		bars := make([]MinuteBar, 0, len(minuteBars[key]))
		for _, bar := range minuteBars[key] {
			bars = append(bars, bar)
		}
		sort.Slice(bars, func(i, j int) bool { return bars[i].At.Before(bars[j].At) })
		if !supportedRSIVenue(market, key.venue) {
			for _, timeframe := range []string{"1m", "5m"} {
				out = append(out, latestRSIValue{Venue: key.venue, Session: key.session, Timeframe: timeframe, Source: latestRSISource(sources[key]), Reason: "미지원"})
			}
			continue
		}
		oneMinute := make([]rsiBucket, 0, len(bars))
		fiveMinuteByStart := map[int64]rsiBucket{}
		for _, bar := range bars {
			oneMinute = append(oneMinute, rsiBucket{closeAt: bar.At, close: bar.Close})
			bucketStart := bar.At.Truncate(5 * time.Minute)
			if bucketStart.Add(5 * time.Minute).After(now) {
				continue
			}
			old, exists := fiveMinuteByStart[bucketStart.Unix()]
			if !exists || bar.At.After(old.closeAt) {
				fiveMinuteByStart[bucketStart.Unix()] = rsiBucket{closeAt: bar.At, close: bar.Close}
			}
		}
		fiveMinute := make([]rsiBucket, 0, len(fiveMinuteByStart))
		for _, bar := range fiveMinuteByStart {
			fiveMinute = append(fiveMinute, bar)
		}
		sort.Slice(fiveMinute, func(i, j int) bool { return fiveMinute[i].closeAt.Before(fiveMinute[j].closeAt) })
		for _, series := range []struct {
			timeframe string
			bars      []rsiBucket
		}{{"1m", oneMinute}, {"5m", fiveMinute}} {
			item := latestRSIValue{Venue: key.venue, Session: key.session, Timeframe: series.timeframe, Source: latestRSISource(sources[key]), Count: len(series.bars)}
			if len(series.bars) > 0 {
				last := series.bars[len(series.bars)-1].closeAt
				item.LastBarAt = &last
			}
			if len(series.bars) < liveRSIPeriod+1 {
				item.Reason = "계산 대기"
			} else if value, ok := wilderRSI(series.bars, liveRSIPeriod); ok {
				item.Value = &value
			} else {
				item.Reason = "평균 하락폭 0"
			}
			out = append(out, item)
		}
	}
	return out
}

func latestRSISource(sources map[string]bool) string {
	var names []string
	for name := range sources {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, " + ")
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

// wilderRSI matches AT app/services/technical_math.py calculate_rsi_series:
// ewm(alpha=1/period, min_periods=period, adjust=False) over all close deltas.
// The leading missing close difference is converted to a zero gain/loss.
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

func formatLatestRSITime(value *time.Time) string {
	if value == nil {
		return "미확인"
	}
	return value.In(kst).Format("2006-01-02 15:04:05 MST")
}
