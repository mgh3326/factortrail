package board

import (
	"math/big"
	"net/http"
	"strconv"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type practiceDoubleResults struct {
	Break, Retest practiceDoubleTrade
}

type practiceDoubleTrade struct {
	Fill, Exit practiceEvent
	Entry, R   string
	minExit    string
	exactR     string
}

// observePracticeDouble compares the two entries independently using the same
// neckline, stop and targets. Manual anchors must precede the saved cursor.
func observePracticeDouble(row predictions.PracticeRow, bars []chartBar, cutoff time.Time, reveal bool, neck *big.Rat, levels chartseries.DoublePriceLevels) (practiceDoubleResults, practiceEvent) {
	var result practiceDoubleResults
	if row.Deadline < 1 || neck == nil {
		return result, practiceEvent{Key: "unavailable"}
	}
	if _, _, event := practiceWindow(row, bars, cutoff, reveal); event.Key != "" {
		return result, event
	}
	window := row
	window.Deadline += chartseries.DoubleRetestBars
	start, n, event := practiceWindow(window, bars, cutoff, true)
	if event.Key != "" {
		return result, event
	}
	short := row.Direction == "bear"
	cmp := func(a, b *big.Rat) int {
		if short {
			return b.Cmp(a)
		}
		return a.Cmp(b)
	}
	breakout := -1
	if price, ok := new(big.Rat).SetString(bars[start].CloseS); ok && cmp(price, neck) > 0 {
		breakout = start
	}
	deadline := start + row.Deadline
	for i := start + 1; i <= start+n; i++ {
		bar := bars[i]
		open, oOK := new(big.Rat).SetString(bar.OpenS)
		high, hOK := new(big.Rat).SetString(bar.HighS)
		low, lOK := new(big.Rat).SetString(bar.LowS)
		closePrice, cOK := new(big.Rat).SetString(bar.CloseS)
		if !bar.Known || bar.Partial || !practiceConsecutive(row, bars[i-1], bar) || !oOK || !hOK || !lOK || !cOK {
			return result, practiceEvent{"unavailable", bar.At}
		}
		if breakout < 0 {
			if cmp(closePrice, neck) > 0 {
				breakout = i
			} else if i == deadline {
				result.Break.Fill = practiceEvent{"break_unfilled", bar.At}
				result.Retest.Fill = practiceEvent{"retest_unfilled", bar.At}
				return result, practiceEvent{"deadline_exit", bar.At}
			}
			continue
		}

		favorable, adverse := high, low
		if short {
			favorable, adverse = low, high
		}
		if i == breakout+1 {
			result.Break.enter(bar.At, open)
		}
		limitBar := false
		if result.Retest.Fill.Key == "" {
			switch {
			case cmp(adverse, neck) < 0:
				entry := open
				limitBar = cmp(open, neck) > 0
				if limitBar {
					entry = neck
				}
				result.Retest.enter(bar.At, entry)
			case i == breakout+chartseries.DoubleRetestBars:
				result.Retest.Fill = practiceEvent{"retest_unfilled", bar.At}
			}
		}
		result.Break.walk(bar.At, open, favorable, adverse, closePrice, levels, cmp, false)
		result.Retest.walk(bar.At, open, favorable, adverse, closePrice, levels, cmp, limitBar)
		if i >= deadline {
			for _, trade := range []*practiceDoubleTrade{&result.Break, &result.Retest} {
				if trade.Fill.Key == "filled" && trade.Exit.Key == "" {
					trade.close("deadline_exit", bar.At, closePrice, levels, cmp)
				}
			}
		}
		if result.Break.Exit.Key != "" && (result.Retest.Exit.Key != "" || result.Retest.Fill.Key == "retest_unfilled") {
			key := "evaluated"
			if result.Break.Exit.Key == "deadline_exit" || result.Retest.Exit.Key == "deadline_exit" {
				key = "deadline_exit"
			}
			return result, practiceEvent{key, bar.At}
		}
	}

	// A breakout can keep the retest open beyond the original deadline.
	needed := row.Deadline
	if breakout >= start && result.Retest.Fill.Key == "" {
		needed = max(needed, breakout-start+chartseries.DoubleRetestBars)
	}
	window.Deadline = needed
	if n < needed && practiceDeadlineClosed(window, bars[start], cutoff) {
		return result, practiceEvent{Key: "unavailable"}
	}
	return result, practiceEvent{Key: "pending"}
}

func (t *practiceDoubleTrade) enter(at time.Time, price *big.Rat) {
	t.Fill, t.Entry = practiceEvent{"filled", at}, exactDecimal(price)
}

func (t *practiceDoubleTrade) close(key string, at time.Time, price *big.Rat, levels chartseries.DoublePriceLevels, cmp func(*big.Rat, *big.Rat) int) {
	entry, _ := exactPrice(t.Entry)
	t.Exit = practiceEvent{key, at}
	if cmp(entry, levels.Stop) <= 0 {
		t.Exit.Key = "unresolved"
		return
	}
	risk := new(big.Rat).Sub(entry, levels.Stop)
	reward := new(big.Rat).Sub(price, entry)
	if t.minExit != "" {
		firstExit, _ := exactPrice(t.minExit)
		reward.Add(reward, new(big.Rat).Sub(firstExit, entry))
		reward.Quo(reward, big.NewRat(2, 1))
	}
	reward.Quo(reward, risk)
	t.exactR, t.R = reward.RatString(), exactDecimal(reward)
}

func (t *practiceDoubleTrade) walk(at time.Time, open, favorable, adverse, last *big.Rat, levels chartseries.DoublePriceLevels, cmp func(*big.Rat, *big.Rat) int, limitBar bool) {
	if t.Fill.Key != "filled" || t.Exit.Key != "" {
		return
	}
	entry, _ := exactPrice(t.Entry)
	walk := func(favorableFirst bool) practiceDoubleTrade {
		state := *t
		up := func(price *big.Rat, gap bool) {
			if state.Exit.Key != "" {
				return
			}
			if state.minExit == "" && cmp(price, levels.MinTarget) >= 0 {
				first := levels.MinTarget
				if gap {
					first = price
				}
				state.minExit = exactDecimal(first)
			}
			if cmp(price, levels.MaxTarget) >= 0 {
				second := levels.MaxTarget
				if gap {
					second = price
				}
				state.close("max_target", at, second, levels, cmp)
			}
		}
		down := func(price *big.Rat, gap bool) {
			stop := levels.Stop
			key := "stopped"
			if state.minExit != "" {
				stop, key = entry, "break_even"
			}
			if state.Exit.Key == "" && cmp(price, stop) <= 0 {
				if gap {
					stop = price
				}
				state.close(key, at, stop, levels, cmp)
			}
		}
		if limitBar {
			// When the favorable extreme came first the order was still
			// resting. After the adverse extreme only the close is known.
			if favorableFirst {
				down(adverse, false)
				up(last, false)
			} else {
				down(adverse, false)
				up(favorable, false)
				down(last, false)
			}
			return state
		}
		down(open, true)
		up(open, true)
		if favorableFirst {
			up(favorable, false)
			down(adverse, false)
		} else {
			down(adverse, false)
			up(favorable, false)
		}
		up(last, false)
		down(last, false)
		return state
	}
	a, b := walk(true), walk(false)
	if a != b {
		t.Exit = practiceEvent{"unresolved", at}
		return
	}
	*t = a
}

const (
	doubleNextOpen    = "next_open"
	doubleRetestLimit = "retest_limit"
)

var doubleEntryText = map[string]string{doubleNextOpen: "돌파 다음 봉", doubleRetestLimit: "넥라인 되돌림 지정가"}

func practiceDoubleForm(r *http.Request, row *predictions.PracticeRow, bars []chartBar) bool {
	top := row.Kind == chartseries.PatternDoubleTop
	d := &predictions.PracticeDoubleAnchors{
		FirstShape:  r.PostFormValue("double_first_shape"),
		SecondShape: r.PostFormValue("double_second_shape"),
		EntryStyle:  r.PostFormValue("double_entry"),
	}
	row.Double = d
	if !validDoubleShape(d.FirstShape) || !validDoubleShape(d.SecondShape) || doubleEntryText[d.EntryStyle] == "" {
		return false
	}
	previous := -1
	for i, pick := range []struct {
		name  string
		point *predictions.PracticeDiamondPoint
	}{{"first", &d.First}, {"neck", &d.Neck}, {"second", &d.Second}} {
		unix, err := strconv.ParseInt(r.PostFormValue("double_"+pick.name+"_t"), 10, 64)
		if err != nil {
			return false
		}
		at := time.Unix(unix, 0)
		idx := practiceIndex(bars, at)
		if idx <= previous || !bars[idx].At.Equal(at) || !bars[idx].Known || bars[idx].Partial {
			return false
		}
		bar := bars[idx]
		raw := bar.LowS
		if top != (i == 1) {
			raw = bar.HighS
		}
		price, ok := new(big.Rat).SetString(raw)
		if !ok || price.Sign() <= 0 {
			return false
		}
		*pick.point = predictions.PracticeDiamondPoint{At: bar.At, Price: exactDecimal(price)}
		previous = idx
	}
	neck, levels, ok := practiceDoubleLevels(*d, top)
	if !ok || levels.Stop.Sign() <= 0 || levels.MaxTarget.Sign() <= 0 {
		return false
	}
	// An earlier breakout would make the next-open entry retrospective.
	for i := previous; i < len(bars)-1; i++ {
		bar := bars[i]
		closePrice, ok := new(big.Rat).SetString(bar.CloseS)
		if !bar.Known || bar.Partial || !practiceConsecutive(*row, bars[i-1], bar) || !ok {
			return false
		}
		if comparison := closePrice.Cmp(neck); (top && comparison < 0) || (!top && comparison > 0) {
			return false
		}
	}
	row.Direction, row.Top, row.Bottom = "bull", d.Neck.Price, d.Second.Price
	if top {
		row.Direction, row.Top, row.Bottom = "bear", d.Second.Price, d.Neck.Price
	}
	row.Stop, row.Target = exactDecimal(levels.Stop), exactDecimal(levels.MaxTarget)
	return true
}

func validDoubleShape(s string) bool {
	return s == chartseries.DoubleAdam || s == chartseries.DoubleEve
}

func practiceDoubleLevels(d predictions.PracticeDoubleAnchors, top bool) (*big.Rat, chartseries.DoublePriceLevels, bool) {
	first, _ := exactPrice(d.First.Price)
	neck, _ := exactPrice(d.Neck.Price)
	second, _ := exactPrice(d.Second.Price)
	levels, ok := chartseries.DoubleLevels(first, neck, second, top)
	return neck, levels, ok
}

func fillPracticeDoubleRecord(record *practiceRecord, bars []chartBar, cutoff time.Time, reveal bool) {
	row := record.PracticeRow
	d := row.Double
	record.DoubleGuess = doubleCombinationText[d.FirstShape+"_"+d.SecondShape]
	neck, levels, ok := practiceDoubleLevels(*d, row.Kind == chartseries.PatternDoubleTop)
	if !ok {
		record.Outcome = practiceEventText(practiceEvent{Key: "unavailable"})
		return
	}
	result, event := observePracticeDouble(row, bars, cutoff, reveal, neck, levels)
	record.Outcome = practiceEventText(event)
	if event.Key == "unavailable" || !reveal && event.Key == "pending" {
		return
	}
	record.Provisional = event.Key == "pending"
	record.DoubleAnswer = "탐지 결과 · 앵커 봉 자료 부족"
	n := 0
	for n < len(bars) && !bars[n].End.After(cutoff) {
		n++
	}
	visible := func(at time.Time) bool {
		idx := practiceIndex(bars[:n], at)
		return idx >= 0 && bars[idx].At.Equal(at) && bars[idx].Known && !bars[idx].Partial
	}
	if visible(d.First.At) && visible(d.Neck.At) && visible(d.Second.At) {
		record.DoubleAnswer = "탐지 결과 · 일치하는 패턴 없음"
		_, patterns := practicePatterns(row.Market, row.TF, practiceSeriesSession(row.Market, row.TF, ""), bars[:n])
		for _, p := range patterns {
			if p.Double != nil && p.Kind == row.Kind && p.FirstAt.Equal(d.First.At) && p.SecondAt.Equal(d.Second.At) {
				record.DoubleAnswer = "탐지 결과 · " + doubleCombinationText[p.Double.Combination] + " · 넥라인 " + exactDecimal(p.Neckline)
				break
			}
		}
	}
	for _, item := range []struct {
		style string
		trade practiceDoubleTrade
	}{{doubleNextOpen, result.Break}, {doubleRetestLimit, result.Retest}} {
		name := doubleEntryText[item.style]
		if item.style == d.EntryStyle {
			name += " (선택)"
		}
		record.DoubleTrades = append(record.DoubleTrades, practiceCupHalfView{
			Name: name, Fill: practiceEventText(item.trade.Fill), Exit: practiceEventText(item.trade.Exit),
			EntryPrice: item.trade.Entry, R: item.trade.R,
		})
	}
}
