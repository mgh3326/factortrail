package board

import (
	"math/big"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type practiceEvent struct {
	Key string
	At  time.Time
}

type practiceOutcome struct {
	Result      practiceEvent
	Touches     []practiceEvent
	Provisional bool
}

func exactDecimal(price *big.Rat) string {
	if price == nil {
		return ""
	}
	digits, exact := price.FloatPrec()
	if !exact {
		digits = 12
	}
	text := price.FloatString(digits)
	if strings.Contains(text, ".") {
		text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	}
	return text
}

func boxPrices(top, bottom, stop, target *big.Rat) *practiceBoxPrices {
	decimal := func(price *big.Rat) string {
		if price == nil {
			return ""
		}
		digits, _ := price.FloatPrec()
		return price.FloatString(digits)
	}
	return &practiceBoxPrices{decimal(top), decimal(bottom), decimal(stop), decimal(target)}
}

func practiceLevels(row predictions.PracticeRow) (fairValueGap, *big.Rat, bool) {
	g := fairValueGap{Bull: row.Direction == "bull"}
	if !g.Bull && row.Direction != "bear" {
		return g, nil, false
	}
	var target *big.Rat
	for i, raw := range []string{row.Top, row.Bottom, row.Stop, row.Target} {
		level, ok := exactPrice(raw)
		if !ok || level.Sign() <= 0 {
			return g, nil, false
		}
		switch i {
		case 0:
			g.Top = level
		case 1:
			g.Bottom = level
		case 2:
			g.Stop = level
		case 3:
			target = level
		}
	}
	near, far := g.Top, g.Bottom
	if !g.Bull {
		near, far = far, near
	}
	g.Mid = new(big.Rat).Quo(new(big.Rat).Add(g.Top, g.Bottom), big.NewRat(2, 1))
	return g, target, g.Top.Cmp(g.Bottom) > 0 && g.compare(g.Stop, far) <= 0 && g.compare(target, near) > 0
}

// observePractice uses the first Deadline bars after the saved cursor. A
// missing observation can conceal the first touch or stop, so evidence after
// a gap cannot resolve the row. On demand, terminal outcomes can be known
// before the deadline. A touch alone is provisional until that deadline.
func observePractice(row predictions.PracticeRow, bars []chartBar, cutoff time.Time, onDemand bool) practiceOutcome {
	result := practiceOutcome{Result: practiceEvent{Key: "pending"}}
	g, target, valid := practiceLevels(row)
	if !valid || row.Deadline < 1 {
		result.Result.Key = "unavailable"
		return result
	}
	start := practiceIndex(bars, row.CursorAt)
	if start < 0 || !bars[start].At.Equal(row.CursorAt) {
		if !row.CursorAt.Before(cutoff) {
			return result
		}
		result.Result.Key = "unavailable"
		return result
	}

	near, far := g.Top, g.Bottom
	nearKey, farKey := "touched_top", "touched_bottom"
	if !g.Bull {
		near, far = far, near
		nearKey, farKey = farKey, nearKey
	}
	after := bars[start+1:]
	n := 0
	for n < len(after) && n < row.Deadline && !after[n].End.After(cutoff) {
		n++
	}
	if n < row.Deadline && !onDemand {
		return result
	}
	deepest := practiceEvent{Key: "not_reached"}
	seen := make(map[string]bool)
	for i, bar := range after[:n] {
		high, hOK := exactPrice(bar.HighS)
		low, lOK := exactPrice(bar.LowS)
		closePrice, cOK := exactPrice(bar.CloseS)
		previous := bars[start+i]
		gap := !practiceConsecutive(row, previous, bar)
		if gap || !bar.Known || bar.Partial || !hOK || !lOK || !cOK {
			result.Result = practiceEvent{"unavailable", bar.At}
			return result
		}
		b := fvgBar{obBar: obBar{High: high, Low: low}}
		reached := func(level *big.Rat) bool { return g.compare(g.wick(b), level) <= 0 }
		opposite := high
		if !g.Bull {
			opposite = low
		}
		stopHit := reached(g.Stop)
		targetHit := g.compare(opposite, target) >= 0
		firstContact := !seen[nearKey]
		contact := reached(near)
		for _, touch := range []struct {
			key   string
			level *big.Rat
		}{{nearKey, near}, {"touched_mid", g.Mid}, {farKey, far}} {
			if reached(touch.level) && !seen[touch.key] {
				event := practiceEvent{touch.key, bar.At}
				result.Touches = append(result.Touches, event)
				seen[touch.key] = true
				if !seen["closed_through"] {
					deepest = event
				}
			}
		}
		if !seen["closed_through"] && g.compare(closePrice, far) < 0 {
			deepest = practiceEvent{"closed_through", bar.At}
			seen[deepest.Key] = true
			result.Touches = append(result.Touches, deepest)
		}

		switch {
		case targetHit && (stopHit || firstContact && contact):
			result.Result = practiceEvent{"unresolved", bar.At}
			return result
		case stopHit:
			result.Result = practiceEvent{"stopped", bar.At}
			return result
		case targetHit && firstContact:
			result.Result = practiceEvent{"target_first", bar.At}
			return result
		}
	}
	if n > 0 {
		if deepest.Key == "not_reached" {
			deepest.At = after[n-1].At
		}
		result.Result = deepest
		result.Provisional = n < row.Deadline
	}
	return result
}

func practiceConsecutive(row predictions.PracticeRow, previous, bar chartBar) bool {
	if row.Market == "upbit" || row.Market == "binance" {
		return bar.At.Equal(previous.End)
	}
	if row.TF == "1d" {
		return bar.Follows
	}
	return bar.Follows || chartseries.RegularSessionRollover(row.Market, previous.At, previous.End, bar.At)
}
