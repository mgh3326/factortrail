package board

import (
	"math/big"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/topdown"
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
	Diamond     *practiceDiamondOutcome
	Ladder      *practiceLadderOutcome
}

type practiceCupHalf struct {
	Fill, Exit            practiceEvent
	EntryPrice, ExitPrice string
	R                     string
	entry                 *big.Rat
}

type practiceCupOutcome struct {
	Break, Retest practiceCupHalf
}

func exactDecimal(price *big.Rat) string { return topdown.ExactDecimal(price) }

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

func observePractice(row predictions.PracticeRow, bars []chartBar, cutoff time.Time, onDemand bool) practiceOutcome {
	result := observePracticeContacts(row, bars, cutoff, onDemand)
	if practiceUsesLadder(row.Kind) {
		result.Ladder = observePracticeLadder(row, bars, cutoff, onDemand)
	}
	return result
}

// observePracticeContacts uses the first Deadline bars after the saved cursor. A
// missing observation can conceal the first touch or stop, so evidence after
// a gap cannot resolve the row. On demand, terminal outcomes can be known
// before the deadline. A touch alone is provisional until that deadline.
func observePracticeContacts(row predictions.PracticeRow, bars []chartBar, cutoff time.Time, onDemand bool) practiceOutcome {
	result := practiceOutcome{Result: practiceEvent{Key: "pending"}}
	if row.Kind == chartseries.PatternCup {
		return observePracticeCup(row, bars, cutoff, onDemand)
	}
	if row.Kind == predictions.PracticeDiamond {
		return observePracticeDiamond(row, bars, cutoff, onDemand)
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
	if n < row.Deadline && practiceDeadlineClosed(row, bars[start], cutoff) {
		result.Result.Key = "unavailable"
		return result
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
	if n < row.Deadline && !onDemand && !practiceDeadlineClosed(row, bars[start], cutoff) {
		return 0, 0, practiceEvent{Key: "pending"}
	}
	return start, n, practiceEvent{}
}

func practiceDeadlineClosed(row predictions.PracticeRow, anchor chartBar, cutoff time.Time) bool {
	step := chartMarketStep(row.Market, row.TF)
	if step <= 0 || row.Deadline < 1 || anchor.End.IsZero() {
		return false
	}
	if row.Market == "kr" || row.Market == "us" {
		_, closed := practiceEquityDeadlineEnd(row.Market, anchor.At, cutoff, step, row.Deadline)
		return closed
	}
	return !anchor.End.Add(time.Duration(row.Deadline) * step).After(cutoff)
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
		// Use the chart reader's exact numeric syntax, including exponent notation.
		open, oOK := new(big.Rat).SetString(bar.OpenS)
		high, hOK := new(big.Rat).SetString(bar.HighS)
		low, lOK := new(big.Rat).SetString(bar.LowS)
		closePrice, cOK := new(big.Rat).SetString(bar.CloseS)
		if !practiceConsecutive(row, bars[i-1], bar) || !bar.Known || bar.Partial || !oOK || !hOK || !lOK || !cOK {
			out.Result = practiceEvent{"unavailable", bar.At}
			return out
		}

		result := observeCupBar(cup, levels, stop, risk, bar.At, open, high, low)
		if result == "unresolved" {
			out.Result = practiceEvent{result, bar.At}
			return out
		}
		if result != "" {
			return finish(result, bar.At)
		}
		if i == start+row.Deadline {
			cup.Break.close("deadline_exit", bar.At, closePrice, risk)
			cup.Retest.close("deadline_exit", bar.At, closePrice, risk)
			return finish("deadline_exit", bar.At)
		}
	}
	if practiceDeadlineClosed(row, bars[start], cutoff) {
		out.Result.Key = "unavailable"
		return out
	}
	out.Result.Key = "pending"
	out.Provisional = n > 0
	return out
}

func (half *practiceCupHalf) enter(at time.Time, price *big.Rat) {
	half.Fill = practiceEvent{"filled", at}
	half.EntryPrice = exactDecimal(price)
	half.entry = price
}

func (half *practiceCupHalf) close(key string, at time.Time, price, risk *big.Rat) {
	if half.Fill.Key != "filled" || half.Exit.Key != "" {
		return
	}
	half.Exit = practiceEvent{key, at}
	half.ExitPrice = exactDecimal(price)
	reward := new(big.Rat).Sub(price, half.entry)
	// The original neckline-to-stop distance defines one R for the plan.
	half.R = exactDecimal(reward.Quo(reward, risk))
}

func observeCupBar(cup *practiceCupOutcome, levels chartseries.CupLevels, stop, risk *big.Rat, at time.Time, open, high, low *big.Rat) string {
	neck := levels.Neckline
	retestPending := cup.Break.Fill.Key == "filled" && cup.Retest.Fill.Key == ""
	closeAtOpen := func(half *practiceCupHalf, target *big.Rat, key string) {
		switch {
		case open.Cmp(stop) <= 0:
			half.close("stopped", at, open, risk)
		case open.Cmp(target) >= 0:
			half.close(key, at, open, risk)
		}
	}

	// Apply the first print to held halves, then to entries eligible on this bar.
	closeAtOpen(&cup.Break, levels.MinTarget, "min_target")
	closeAtOpen(&cup.Retest, levels.MaxTarget, "max_target")
	if cup.Break.Fill.Key == "" && open.Cmp(neck) >= 0 {
		cup.Break.enter(at, open)
		closeAtOpen(&cup.Break, levels.MinTarget, "min_target")
	}
	if retestPending && open.Cmp(neck) <= 0 {
		cup.Retest.enter(at, open)
		closeAtOpen(&cup.Retest, levels.MaxTarget, "max_target")
	}
	switch {
	case open.Cmp(stop) <= 0:
		return "stopped"
	case cup.Retest.Exit.Key == "max_target":
		return "max_target"
	case cup.Break.Exit.Key == "min_target" && cup.Retest.Fill.Key == "":
		return "min_target"
	}

	// Each sweep visits reachable levels in price order. Compare the two
	// possible orders of the extremes and keep events common to both.
	walk := func(state practiceCupOutcome, highFirst bool) (practiceCupOutcome, string) {
		up := func(from *big.Rat) string {
			if from.Cmp(neck) <= 0 && high.Cmp(neck) > 0 && state.Break.Fill.Key == "" {
				state.Break.enter(at, neck)
			}
			if from.Cmp(levels.MinTarget) < 0 && high.Cmp(levels.MinTarget) >= 0 {
				state.Break.close("min_target", at, levels.MinTarget, risk)
				if state.Break.Exit.Key == "min_target" && state.Retest.Fill.Key == "" {
					return "min_target"
				}
			}
			if from.Cmp(levels.MaxTarget) < 0 && high.Cmp(levels.MaxTarget) >= 0 {
				state.Retest.close("max_target", at, levels.MaxTarget, risk)
				if state.Retest.Exit.Key == "max_target" {
					return "max_target"
				}
			}
			return ""
		}
		down := func(from *big.Rat) string {
			if retestPending && state.Retest.Fill.Key == "" && from.Cmp(neck) > 0 && low.Cmp(neck) <= 0 {
				state.Retest.enter(at, neck)
			}
			if from.Cmp(stop) > 0 && low.Cmp(stop) <= 0 {
				state.Break.close("stopped", at, stop, risk)
				state.Retest.close("stopped", at, stop, risk)
				return "stopped"
			}
			return ""
		}

		var result string
		if highFirst {
			if result = up(open); result == "" {
				result = down(high)
			}
		} else if result = down(open); result == "" {
			result = up(low)
		}
		return state, result
	}

	highFirst, highResult := walk(*cup, true)
	lowFirst, lowResult := walk(*cup, false)
	*cup = highFirst
	if highFirst == lowFirst && highResult == lowResult {
		return highResult
	}
	unknown := practiceEvent{"unresolved", at}
	merge := func(half *practiceCupHalf, other practiceCupHalf) {
		if half.Fill != other.Fill || half.EntryPrice != other.EntryPrice {
			*half = practiceCupHalf{Fill: unknown}
		} else if half.Exit != other.Exit || half.ExitPrice != other.ExitPrice {
			half.Exit, half.ExitPrice, half.R = unknown, "", ""
		}
	}
	merge(&cup.Break, lowFirst.Break)
	merge(&cup.Retest, lowFirst.Retest)
	return "unresolved"
}

func practiceConsecutive(row predictions.PracticeRow, previous, bar chartBar) bool {
	return topdown.Consecutive(row.Market, row.TF, previous, bar)
}
