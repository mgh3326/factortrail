// Package markettime holds the one definition of the market time zones and of
// each bar timeframe's length.
package markettime

import (
	"time"
	_ "time/tzdata" // New York must load in a minimal container
)

// KST is Korean time, which has no daylight saving time.
var KST = time.FixedZone("KST", 9*60*60)

// NewYork is the US market time zone.
var NewYork = func() *time.Location {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		panic(err) // the embedded zone data is broken
	}
	return loc
}()

// Step is the length of a bar of tf, or zero for an unknown timeframe.
func Step(tf string) time.Duration {
	switch tf {
	case "1m":
		return time.Minute
	case "15m":
		return 15 * time.Minute
	case "1h":
		return time.Hour
	case "4h":
		return 4 * time.Hour
	case "12h":
		return 12 * time.Hour
	case "1d":
		return 24 * time.Hour
	case "1w":
		return 7 * 24 * time.Hour
	}
	return 0
}

// Steps maps each of tfs to its length. An unknown timeframe is a programming
// error and panics.
func Steps(tfs ...string) map[string]time.Duration {
	out := make(map[string]time.Duration, len(tfs))
	for _, tf := range tfs {
		step := Step(tf)
		if step == 0 {
			panic("markettime: unknown timeframe " + tf)
		}
		out[tf] = step
	}
	return out
}
