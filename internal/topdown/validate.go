package topdown

import (
	"math/big"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/riskreward"
)

// The text limits of a plan.
const (
	MaxNote          = 500
	MaxEvidenceOther = 200
)

// Trends and Directions are the closed values of a plan's higher-timeframe
// trend and side.
var (
	Trends     = []string{"up", "down", "range"}
	Directions = []string{"bull", "bear"}
)

// Corners are the two points of the zone box: the open time of a zone-timeframe
// bar and a price for each.
type Corners struct {
	StartAt, EndAt time.Time
	PriceA, PriceB string
}

// Check applies the save rules to row, whose text fields, deadline and
// TriggerAt are already set, and fills its zone and evidence. It returns "" or
// the first rule that failed.
func Check(row *predictions.TopDownPracticeRow, zone Corners, evidence []string, trigger Bar, zoneBars []Bar) string {
	switch {
	case !trigger.Known || trigger.Partial:
		return "the trigger bar is missing or incomplete"
	case !slices.Contains(Trends, row.HTFTrend):
		return "htf_trend is up, down or range"
	case !slices.Contains(Directions, row.Direction):
		return "direction is bull or bear"
	case row.Deadline < 1 || row.Deadline > predictions.PracticeMaxDeadline:
		return "deadline is 1 to 180 bars"
	case !utf8.ValidString(row.Note) || utf8.RuneCountInString(row.Note) > MaxNote:
		return "note is at most 500 characters"
	case !utf8.ValidString(row.EvidenceOther) || utf8.RuneCountInString(row.EvidenceOther) > MaxEvidenceOther:
		return "evidence_other is at most 200 characters"
	case !TimeframesOrdered(row.Market, row.HTF, row.ZoneTF, row.TriggerTF):
		return "htf, zone_tf and trigger_tf must be chart timeframes of the market, longest first"
	case !SetZone(row, zone, zoneBars, trigger):
		return "the zone needs two different closed zone_tf bars, start before end, ending by the trigger close, and two different positive prices"
	case !pricesValid(row.Market, *row):
		return "entry, stop, target and target2 must be positive decimals on the right sides of entry, target2 beyond target"
	case !setEvidence(row, evidence):
		return "evidence needs at least one distinct listed ground, and evidence_other exactly when other is one of them"
	}
	return ""
}

// SetZone fills the zone of row from two corners on closed zone bars.
func SetZone(row *predictions.TopDownPracticeRow, zone Corners, bars []Bar, trigger Bar) bool {
	start, startFound := BarAt(bars, zone.StartAt)
	end, endFound := BarAt(bars, zone.EndAt)
	if !startFound || !endFound || !start.At.Before(end.At) || end.End.After(trigger.End) {
		return false
	}
	a, aOK := decimal(zone.PriceA)
	b, bOK := decimal(zone.PriceB)
	if !aOK || !bOK || a.Cmp(b) == 0 {
		return false
	}
	row.ZoneStartAt, row.ZoneEndAt = start.At, end.At
	row.ZoneTop, row.ZoneBottom = zone.PriceA, zone.PriceB
	if a.Cmp(b) < 0 {
		row.ZoneTop, row.ZoneBottom = zone.PriceB, zone.PriceA
	}
	return true
}

func decimal(raw string) (*big.Rat, bool) {
	if len(raw) > 64 || strings.Trim(raw, "0123456789.") != "" {
		return nil, false
	}
	price, ok := ExactPrice(raw)
	return price, ok && price.Sign() > 0
}

func pricesValid(market string, row predictions.TopDownPracticeRow) bool {
	for _, raw := range []string{row.Entry, row.Stop, row.Target} {
		if _, ok := decimal(raw); !ok {
			return false
		}
	}
	if row.Target2 != "" {
		if _, ok := decimal(row.Target2); !ok {
			return false
		}
	}
	side := "long"
	if row.Direction == "bear" {
		side = "short"
	}
	targets := []string{row.Target}
	if row.Target2 != "" {
		targets = append(targets, row.Target2)
	}
	if _, reason := riskreward.Calculate(riskreward.Input{Market: market, Side: side, Entry: row.Entry, Stop: row.Stop, Targets: targets}); reason != "" {
		return false
	}
	if row.Target2 == "" {
		return true
	}
	first, _ := ExactPrice(row.Target)
	second, _ := ExactPrice(row.Target2)
	if row.Direction == "bull" {
		return second.Cmp(first) > 0
	}
	return second.Cmp(first) < 0
}

func setEvidence(row *predictions.TopDownPracticeRow, keys []string) bool {
	seen := map[string]bool{}
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if !slices.Contains(predictions.TopDownEvidenceKeys, key) || seen[key] {
			return false
		}
		seen[key] = true
		row.Evidence = append(row.Evidence, key)
	}
	if len(row.Evidence) == 0 {
		return false
	}
	return seen["other"] == (row.EvidenceOther != "")
}
