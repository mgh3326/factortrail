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
	Cup         *practiceCupOutcome
}

type practiceCupHalf struct {
	Fill, Exit            practiceEvent
	EntryPrice, ExitPrice string
	R                     string
}

type practiceCupOutcome struct {
	Break, Retest practiceCupHalf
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
	if row.Kind == chartseries.PatternCup {
		return observePracticeCup(row, bars, cutoff, onDemand)
	}
	g, target, valid := practiceLevels(row)
	if !valid || row.Deadline < 1 {
		result.Result.Key = "unavailable"
		return result
	}
	start, n, event := practiceWindow(row, bars, cutoff, onDemand)
	if event.Key != "" {
		result.Result = event
		return result
	}
	after := bars[start+1:]

	near, far := g.Top, g.Bottom
	nearKey, farKey := "touched_top", "touched_bottom"
	if !g.Bull {
		near, far = far, near
		nearKey, farKey = farKey, nearKey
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

// practiceWindow bounds both evaluations to closed bars strictly after the cursor.
func practiceWindow(row predictions.PracticeRow, bars []chartBar, cutoff time.Time, onDemand bool) (int, int, practiceEvent) {
	start := practiceIndex(bars, row.CursorAt)
	if start < 0 || !bars[start].At.Equal(row.CursorAt) {
		if !row.CursorAt.Before(cutoff) {
			return 0, 0, practiceEvent{Key: "pending"}
		}
		return 0, 0, practiceEvent{Key: "unavailable"}
	}
	after := bars[start+1:]
	n := 0
	for n < len(after) && n < row.Deadline && !after[n].End.After(cutoff) {
		n++
	}
	if n < row.Deadline && !onDemand {
		return 0, 0, practiceEvent{Key: "pending"}
	}
	return start, n, practiceEvent{}
}

func observePracticeCup(row predictions.PracticeRow, bars []chartBar, cutoff time.Time, onDemand bool) practiceOutcome {
	levels, _, stop, valid := practiceCupAnchorLevels(row.Cup)
	if !valid || row.Deadline < 1 {
		return practiceOutcome{Result: practiceEvent{Key: "unavailable"}}
	}
	start, n, event := practiceWindow(row, bars, cutoff, onDemand)
	if event.Key != "" {
		return practiceOutcome{Result: event}
	}

	cup := &practiceCupOutcome{}
	out := practiceOutcome{Cup: cup}
	neck := levels.Neckline
	risk := new(big.Rat).Sub(neck, stop)
	fill := func(half *practiceCupHalf, at time.Time) {
		half.Fill = practiceEvent{"filled", at}
		half.EntryPrice = exactDecimal(neck)
	}
	exit := func(half *practiceCupHalf, key string, at time.Time, price *big.Rat) {
		if half.Fill.Key != "filled" || half.Exit.Key != "" {
			return
		}
		half.Exit = practiceEvent{key, at}
		half.ExitPrice = exactDecimal(price)
		reward := new(big.Rat).Sub(price, neck)
		half.R = exactDecimal(reward.Quo(reward, risk))
	}
	finish := func(key string, at time.Time) practiceOutcome {
		if cup.Break.Fill.Key == "" {
			cup.Break.Fill = practiceEvent{"break_unfilled", at}
		}
		if cup.Retest.Fill.Key == "" {
			cup.Retest.Fill = practiceEvent{"retest_unfilled", at}
		}
		out.Result = practiceEvent{key, at}
		return out
	}
	for i := start + 1; i <= start+n; i++ {
		bar := bars[i]
		high, hOK := exactPrice(bar.HighS)
		low, lOK := exactPrice(bar.LowS)
		closePrice, cOK := exactPrice(bar.CloseS)
		if !practiceConsecutive(row, bars[i-1], bar) || !bar.Known || bar.Partial || !hOK || !lOK || !cOK {
			out.Result = practiceEvent{"unavailable", bar.At}
			return out
		}

		stopHit := low.Cmp(stop) <= 0
		retestHit := cup.Break.Fill.Key == "filled" && cup.Retest.Fill.Key == "" && low.Cmp(neck) <= 0
		retestAndTarget := retestHit && high.Cmp(levels.MinTarget) >= 0
		var open *big.Rat
		if stopHit || retestAndTarget {
			// Match chartseries.Bar.HasPrices, including exponent notation.
			open, _ = new(big.Rat).SetString(bar.OpenS)
		}
		if stopHit && open != nil && open.Cmp(stop) <= 0 {
			exit(&cup.Break, "stopped", bar.At, stop)
			exit(&cup.Retest, "stopped", bar.At, stop)
			return finish("stopped", bar.At)
		}
		if cup.Break.Fill.Key == "" {
			breakHit := high.Cmp(neck) > 0
			switch {
			case breakHit && stopHit:
				return practiceOutcome{Result: practiceEvent{"unresolved", bar.At}}
			case stopHit:
				return finish("stopped", bar.At)
			case breakHit:
				fill(&cup.Break, bar.At)
			}
		} else if retestHit {
			if retestAndTarget {
				switch {
				case open != nil && open.Cmp(levels.MinTarget) >= 0:
					exit(&cup.Break, "min_target", bar.At, levels.MinTarget)
					return finish("min_target", bar.At)
				case open == nil || open.Cmp(neck) > 0:
					if !stopHit {
						exit(&cup.Break, "min_target", bar.At, levels.MinTarget)
					}
					cup.Retest.Fill = practiceEvent{"unresolved", bar.At}
					out.Result = practiceEvent{"unresolved", bar.At}
					return out
				}
			}
			// A later retest fills before a stop when no target could precede entry.
			fill(&cup.Retest, bar.At)
		}

		minHit := cup.Break.Fill.Key == "filled" && cup.Break.Exit.Key == "" && high.Cmp(levels.MinTarget) >= 0
		maxHit := cup.Retest.Fill.Key == "filled" && high.Cmp(levels.MaxTarget) >= 0
		if stopHit && (minHit || maxHit) {
			out.Result = practiceEvent{"unresolved", bar.At}
			return out
		}
		if stopHit {
			exit(&cup.Break, "stopped", bar.At, stop)
			exit(&cup.Retest, "stopped", bar.At, stop)
			return finish("stopped", bar.At)
		}
		if minHit {
			exit(&cup.Break, "min_target", bar.At, levels.MinTarget)
			// An earlier target closes the remaining retest opportunity.
			if cup.Retest.Fill.Key == "" {
				return finish("min_target", bar.At)
			}
		}
		if maxHit {
			exit(&cup.Retest, "max_target", bar.At, levels.MaxTarget)
			return finish("max_target", bar.At)
		}
		if i == start+row.Deadline {
			exit(&cup.Break, "deadline_exit", bar.At, closePrice)
			exit(&cup.Retest, "deadline_exit", bar.At, closePrice)
			return finish("deadline_exit", bar.At)
		}
	}
	out.Result.Key = "pending"
	out.Provisional = n > 0
	return out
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
