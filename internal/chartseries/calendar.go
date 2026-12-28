package chartseries

import (
	_ "embed"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/mgh3326/factortrail/internal/markettime"
)

var seoul = markettime.KST
var eastern = markettime.NewYork

//go:embed sessions.txt
var sessionExceptions string

// Weekday exceptions from the XKRX and XNYS snapshots used by AT plus
// published KRX schedule changes. A zero close marks a closure.
type sessionHours struct {
	open, close int
}

var exceptions = func() map[string]sessionHours {
	out := make(map[string]sessionHours)
	for line := range strings.SplitSeq(sessionExceptions, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		for _, entry := range fields[1:] {
			day, hours, _ := strings.Cut(entry, "=")
			open, close := 0, 0
			if openText, closeText, ok := strings.Cut(hours, "-"); ok {
				open, _ = strconv.Atoi(openText)
				close, _ = strconv.Atoi(closeText)
			} else {
				close, _ = strconv.Atoi(hours)
			}
			out[fields[0]+day] = sessionHours{open: open, close: close}
		}
	}
	return out
}()

func clock(day time.Time, minutes int, zone *time.Location) time.Time {
	y, m, d := day.Date()
	return time.Date(y, m, d, minutes/60, minutes%60, 0, 0, zone)
}

func dayOf(market string, t time.Time) time.Time {
	t = t.UTC()
	if market == "kr" {
		t = t.In(seoul)
	}
	return clock(t, 0, time.UTC)
}

// regularClose returns the local close in minutes, zero on a closed day,
// and -1 outside the calendar's supported dates.
func regularClose(market string, day time.Time) int {
	if day.Year() < 2000 || day.Year() > 2050 {
		return -1
	}
	if day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
		return 0
	}
	if close, ok := exceptions[market+day.Format("20060102")]; ok {
		return close.close
	}
	if market == "kr" {
		return 15*60 + 30
	}
	return 16 * 60
}

func dailyEnd(market string, day time.Time) time.Time {
	if market == "crypto" {
		return day.AddDate(0, 0, 1)
	}
	close := regularClose(market, day)
	if close <= 0 {
		return time.Time{}
	}
	if market == "kr" {
		return clock(day, 20*60, seoul).UTC()
	}
	return clock(day, close, eastern).UTC()
}

// DailyEndAfter returns the next supported daily session close strictly after
// after, or zero when the market has none in the calendar. Weekends, closures
// and half-day close times come from the same calendar the bar adjacency rule
// uses.
func DailyEndAfter(market string, after time.Time) time.Time {
	day := dayOf(market, after)
	for i := 0; i < 16; i++ {
		if end := dailyEnd(market, day); end.After(after) {
			return end
		}
		day = day.AddDate(0, 0, 1)
	}
	return time.Time{}
}

// RegularBarsBetween counts completed regular-session bars of step between
// from and to for a market with a regular exchange session (kr or us). Daily
// bars count trading sessions whose market date is strictly after from's date
// and on or before to's date, so weekends and closures do not count as bars.
// Intraday bars count regular-session bars whose start is at or after from and
// whose end is at or before to. It returns zero for unsupported inputs.
func RegularBarsBetween(market string, from, to time.Time, step time.Duration) int {
	if (market != "kr" && market != "us") || step <= 0 || from.IsZero() || to.IsZero() || !to.After(from) {
		return 0
	}
	fromDay, toDay := dayOf(market, from), dayOf(market, to)
	if step == 24*time.Hour {
		count := 0
		for day := fromDay.AddDate(0, 0, 1); !day.After(toDay); day = day.AddDate(0, 0, 1) {
			if regularClose(market, day) > 0 {
				count++
			}
		}
		return count
	}
	count := 0
	for day := fromDay; !day.After(toDay); day = day.AddDate(0, 0, 1) {
		open, close := regularSessionBounds(market, day)
		if open.IsZero() || !open.Before(close) {
			continue
		}
		for start := open; start.Before(close); start = start.Add(step) {
			end := start.Add(step)
			if end.After(close) {
				end = close
			}
			if !start.Before(from) && !end.After(to) {
				count++
			}
		}
	}
	return count
}

func regularSessionBounds(market string, day time.Time) (time.Time, time.Time) {
	closeMin := regularClose(market, day)
	if closeMin <= 0 {
		return time.Time{}, time.Time{}
	}
	openMin := 9*60 + 30
	zone := eastern
	if market == "kr" {
		openMin = 9 * 60
		zone = seoul
	}
	if exception := exceptions[market+day.Format("20060102")]; exception.open != 0 {
		openMin = exception.open
	}
	return clock(day, openMin, zone), clock(day, closeMin, zone)
}

func dailyFollows(market string, a, b time.Time) bool {
	first, next := dayOf(market, a), dayOf(market, b)
	if !next.After(first) {
		return false
	}
	if market == "crypto" {
		return first.AddDate(0, 0, 1).Equal(next)
	}
	for day := first.AddDate(0, 0, 1); !day.After(next); day = day.AddDate(0, 0, 1) {
		if close := regularClose(market, day); close != 0 {
			return close > 0 && day.Equal(next)
		}
	}
	return false
}

var krSegments = map[string][2]int{
	"KRX_AFTER":   {16 * 60, 20 * 60},
	"NXT_PRE":     {8 * 60, 8*60 + 50},
	"NXT_OVERLAP": {9 * 60, 15*60 + 20},
	"NXT_POST":    {15*60 + 40, 20 * 60},
}

func segmentBounds(market, segment string, at time.Time) (time.Time, time.Time) {
	if market == "kr" {
		if segment == "KRX_REGULAR" {
			return regularSessionBounds(market, at.In(seoul))
		}
		bounds, ok := krSegments[segment]
		if ok {
			day := at.In(seoul)
			return clock(day, bounds[0], seoul), clock(day, bounds[1], seoul)
		}
	} else if market == "us" {
		if segment == "US_DAY" {
			// The day-market window is 20:00 ET on D-1 to 04:00 ET on D for
			// the KST date D of at: 10:00–18:00 KST in standard time and
			// 09:00–17:00 KST in daylight time.
			year, month, day := at.In(seoul).Date()
			return time.Date(year, month, day-1, 20, 0, 0, 0, eastern),
				time.Date(year, month, day, 4, 0, 0, 0, eastern)
		}
		day := at.In(eastern)
		close := regularClose(market, day)
		if close > 0 {
			var start, end int
			switch segment {
			case "US_PRE":
				start, end = 4*60, 9*60+30
			case "US_REGULAR":
				start, end = 9*60+30, close
			case "US_POST":
				start, end = close, 20*60
				if close < 16*60 {
					end = 17 * 60
				}
			}
			if end > start {
				return clock(day, start, eastern), clock(day, end, eastern)
			}
		}
	}
	return time.Time{}, time.Time{}
}

// BarSessionWindow returns the stored session_segment window for the retro/v1
// get_bars aggregation rule: KR sessions keep their stored fixed windows even
// on a late-opening day, US windows follow the exchange calendar (early closes
// included), and US day/unknown segments have no window.
func BarSessionWindow(market, segment string, at time.Time) (start, end time.Time, ok bool) {
	switch market {
	case "kr":
		day := at.In(seoul)
		var bounds [2]int
		switch segment {
		case "KRX_REGULAR":
			bounds = [2]int{9 * 60, 15*60 + 30}
		case "KRX_AFTER":
			bounds = [2]int{16 * 60, 20 * 60}
		case "NXT_PRE":
			bounds = [2]int{8 * 60, 8*60 + 50}
		case "NXT_OVERLAP":
			bounds = [2]int{9 * 60, 15*60 + 20}
		case "NXT_POST":
			bounds = [2]int{15*60 + 40, 20 * 60}
		default:
			return time.Time{}, time.Time{}, false
		}
		return clock(day, bounds[0], seoul), clock(day, bounds[1], seoul), true
	case "us":
		if segment != "US_PRE" && segment != "US_REGULAR" && segment != "US_POST" {
			return time.Time{}, time.Time{}, false
		}
		local := at.In(eastern)
		regularOpen, regularCloseAt := regularSessionBounds("us", local)
		if regularOpen.IsZero() || regularCloseAt.IsZero() {
			return time.Time{}, time.Time{}, false
		}
		switch segment {
		case "US_PRE":
			return clock(local, 4*60, eastern), regularOpen, true
		case "US_REGULAR":
			return regularOpen, regularCloseAt, true
		default:
			postClose := 20 * 60
			if regularCloseAt.Before(clock(local, 16*60, eastern)) {
				postClose = 17 * 60
			}
			return regularCloseAt, clock(local, postClose, eastern), true
		}
	}
	return time.Time{}, time.Time{}, false
}

// RegularSessionRollover reports whether a regular-session bar ends at the
// scheduled close and the next bar opens at the next trading day's scheduled open.
func RegularSessionRollover(market string, firstOpen, firstEnd, nextOpen time.Time) bool {
	var segment string
	switch market {
	case "kr":
		segment = "KRX_REGULAR"
	case "us":
		segment = "US_REGULAR"
	default:
		return false
	}
	return sessionRollover(market, segment, firstOpen, firstEnd, nextOpen)
}

func sessionRollover(market, segment string, firstOpen, firstEnd, nextOpen time.Time) bool {
	_, close := segmentBounds(market, segment, firstOpen)
	open, _ := segmentBounds(market, segment, nextOpen)
	return !close.IsZero() && firstEnd.Equal(close) && nextOpen.Equal(open) &&
		dailyFollows(market, firstOpen, nextOpen)
}

// EquityChartSlots returns the session's candle intervals on the calendar date
// containing at. The caller decides which intervals were closed at its cutoff.
func EquityChartSlots(market, segment string, step time.Duration, at time.Time) []Span {
	day := dayOf(market, at)
	if step == 24*time.Hour {
		end := dailyEnd(market, day)
		if end.IsZero() {
			return nil
		}
		start := day
		if market == "kr" {
			start = clock(day, 0, seoul)
		}
		return []Span{{From: start, Until: end}}
	}
	zone := eastern
	if market == "kr" || segment == "US_DAY" {
		zone = seoul
	}
	local := at.In(zone)
	if regularClose(market, clock(local, 0, time.UTC)) <= 0 {
		return nil
	}
	start, end := segmentBounds(market, segment, local)
	if segment == "KRX_REGULAR" || segment == "US_REGULAR" {
		start, end = regularSessionBounds(market, local)
	}
	var slots []Span
	for !start.IsZero() && start.Before(end) {
		next := start.Add(step)
		if next.After(end) {
			next = end
		}
		slots = append(slots, Span{From: start, Until: next})
		start = next
	}
	return slots
}

// EquityChartDate identifies the local trading date of a stored daily candle.
func EquityChartDate(market string, at time.Time) int64 {
	return dayOf(market, at).Unix()
}

// StockOpen returns the regular session open or zero on a closed date.
func StockOpen(market string, at time.Time) time.Time {
	open, _ := regularSessionBounds(market, dayOf(market, at))
	return open.UTC()
}

// StockDay bounds a stored daily read by market date. The regular close
// controls live writes, while the daily end controls scoring. Both closes
// are zero outside a supported trading session.
func StockDay(market string, at time.Time) (from, closeAt, end time.Time) {
	day := dayOf(market, at)
	from = day
	if market == "kr" {
		from = clock(day, 0, seoul).UTC()
	}
	_, closeAt = regularSessionBounds(market, day)
	return from, closeAt.UTC(), dailyEnd(market, day)
}
