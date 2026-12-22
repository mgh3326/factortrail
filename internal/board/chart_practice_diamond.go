package board

import (
	"crypto/sha256"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type practiceDiamondPreview struct {
	Shape, Height, ApexStop, SwingStop, Target, Confirmation string
	Lines                                                    []practiceDiamondLine
}

type practiceDiamondLine struct {
	Name, From, To   string
	FromTime, ToTime int64
}

func practiceDiamondLevels(d *predictions.PracticeDiamondAnchors) (chartseries.DiamondPriceLevels, bool) {
	if d == nil {
		return chartseries.DiamondPriceLevels{}, false
	}
	point := func(p predictions.PracticeDiamondPoint) chartseries.DiamondPoint {
		price, _ := new(big.Rat).SetString(p.Price)
		return chartseries.DiamondPoint{At: p.At, Price: price}
	}
	upper := [3]chartseries.DiamondPoint{point(d.Start), point(d.High), point(d.LowerHigh)}
	lower := [3]chartseries.DiamondPoint{point(d.Start), point(d.Low), point(d.HigherLow)}
	if lower[2].Price == nil || upper[2].Price == nil || lower[2].Price.Cmp(upper[2].Price) >= 0 {
		return chartseries.DiamondPriceLevels{}, false
	}
	return chartseries.DiamondLevels(upper, lower, nil)
}

func practiceDiamondForm(r *http.Request, row *predictions.PracticeRow, bars []chartBar) *practiceDiamondPreview {
	if row.Direction != "bull" && row.Direction != "bear" {
		return nil
	}
	d := new(predictions.PracticeDiamondAnchors)
	fields := []struct {
		name  string
		point *predictions.PracticeDiamondPoint
	}{
		{"start", &d.Start}, {"high", &d.High}, {"low", &d.Low},
		{"lower_high", &d.LowerHigh}, {"higher_low", &d.HigherLow},
	}
	for _, field := range fields {
		unix, err := strconv.ParseInt(r.PostFormValue("diamond_"+field.name+"_t"), 10, 64)
		if err != nil {
			return nil
		}
		at := time.Unix(unix, 0)
		i := practiceIndex(bars, at)
		if i < 0 || !bars[i].At.Equal(at) || !bars[i].Known || bars[i].Partial {
			return nil
		}
		bar := bars[i]
		price := bar.CloseS
		switch field.name {
		case "high", "lower_high":
			price = bar.HighS
		case "low", "higher_low":
			price = bar.LowS
		}
		value, ok := new(big.Rat).SetString(price)
		if !ok {
			return nil
		}
		*field.point = predictions.PracticeDiamondPoint{At: bar.At.UTC(), Price: exactDecimal(value)}
	}
	row.Diamond = d
	levels, ok := practiceDiamondLevels(d)
	if !ok {
		return nil
	}
	first, last := practiceIndex(bars, d.Start.At), practiceIndex(bars, d.LastAt())
	for i := first; i <= last; i++ {
		bar := bars[i]
		high, hOK := new(big.Rat).SetString(bar.HighS)
		low, lOK := new(big.Rat).SetString(bar.LowS)
		if !bar.Known || bar.Partial || !hOK || !lOK ||
			high.Cmp(levels.ShortApexStop) > 0 || low.Cmp(levels.LongApexStop) < 0 ||
			(i > first && !practiceConsecutive(*row, bars[i-1], bar)) {
			return nil
		}
	}
	shape := practiceDiamondTrend(*row, bars[:first+1])
	if shape == "" {
		return nil
	}
	_, apex, swing := practiceDiamondSide(levels, row.Direction)
	row.Top, row.Bottom, row.Stop = exactDecimal(levels.ShortApexStop), exactDecimal(levels.LongApexStop), exactDecimal(apex)
	// The actual target is computed only once a breakout close is observed.
	row.Target = "0"
	sign := "+"
	if row.Direction == "bear" {
		sign = "−"
	}
	p := &practiceDiamondPreview{
		Shape: shape, Height: exactDecimal(levels.Height), ApexStop: row.Stop, SwingStop: exactDecimal(swing),
		Target: "돌파 종가 " + sign + " " + exactDecimal(levels.Height),
	}
	for _, line := range []struct {
		name string
		path chartseries.DiamondLine
	}{
		{"좌상단", levels.UpperLeft}, {"우상단", levels.UpperRight},
		{"좌하단", levels.LowerLeft}, {"우하단", levels.LowerRight},
	} {
		a, b := line.path[0], line.path[1]
		p.Lines = append(p.Lines, practiceDiamondLine{
			Name: line.name, From: exactDecimal(a.Price), To: exactDecimal(b.Price),
			FromTime: a.At.Unix(), ToTime: b.At.Unix(),
		})
	}
	p.Confirmation = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q", []string{
		row.Market, row.Symbol, row.TF, strconv.FormatInt(row.CursorAt.Unix(), 10), row.Direction,
		fmt.Sprintf("%v", *d),
	}))))
	return p
}

// Use the same confirmed swings as the chart. Both pairs must already be
// known when the start bar closes.
func practiceDiamondTrend(row predictions.PracticeRow, bars []chartBar) string {
	start := bars[len(bars)-1]
	first := len(bars) - 1
	for first > 0 && bars[first-1].Known && !bars[first-1].Partial &&
		practiceConsecutive(row, bars[first-1], bars[first]) {
		first--
	}
	series := make([]chartseries.Bar, 0, len(bars)-first)
	for _, bar := range bars[first:] {
		series = append(series, chartseries.Bar{
			Row: chartseries.Row{At: bar.At, High: bar.HighS, Low: bar.LowS},
			End: bar.End, Complete: true,
		})
	}
	q := chartseries.Request{Market: retroMarket(row.Market), TF: row.TF,
		From: bars[first].At, Until: start.End, AsOf: start.End}
	var highs, lows []*big.Rat
	for _, pivot := range chartseries.Detect(q, series).Pivots {
		if pivot.ConfirmedAt.IsZero() || !pivot.At.Before(start.At) {
			continue
		}
		price, ok := new(big.Rat).SetString(pivot.Price)
		if !ok {
			continue
		}
		switch pivot.Kind {
		case "high":
			highs = append(highs, price)
		case "low":
			lows = append(lows, price)
		}
	}
	if len(highs) < 2 || len(lows) < 2 {
		return ""
	}
	h, l := highs[len(highs)-1].Cmp(highs[len(highs)-2]), lows[len(lows)-1].Cmp(lows[len(lows)-2])
	switch {
	case h > 0 && l > 0:
		return "다이아몬드 천장"
	case h < 0 && l < 0:
		return "다이아몬드 바닥"
	default:
		return ""
	}
}

func practiceDiamondSide(levels chartseries.DiamondPriceLevels, direction string) (chartseries.DiamondLine, *big.Rat, *big.Rat) {
	if direction == "bull" {
		return levels.UpperRight, levels.LongApexStop, levels.LongSwingStop
	}
	return levels.LowerRight, levels.ShortApexStop, levels.ShortSwingStop
}

type practiceDiamondOutcome struct {
	Entry                            practiceEventView
	EntryPrice, Target, SecondTarget string
	Variants                         [2]practiceDiamondVariant
}

type practiceDiamondVariant struct {
	Name, Stop, Adverse, Retest string
	Exit                        practiceEventView
	Full, Half                  string
	InvalidRisk                 bool
	Bars                        int
}

func observePracticeDiamond(row predictions.PracticeRow, bars []chartBar, cutoff time.Time, onDemand bool) practiceOutcome {
	levels, ok := practiceDiamondLevels(row.Diamond)
	if !ok || row.Deadline < 1 || (row.Direction != "bull" && row.Direction != "bear") {
		return practiceOutcome{Result: practiceEvent{Key: "unavailable"}}
	}
	start, n, event := practiceWindow(row, bars, cutoff, onDemand)
	if event.Key != "" {
		return practiceOutcome{Result: event}
	}

	line, apex, swing := practiceDiamondSide(levels, row.Direction)
	compare := func(a, b *big.Rat) int { return a.Cmp(b) }
	if row.Direction == "bear" {
		compare = func(a, b *big.Rat) int { return b.Cmp(a) }
	}
	stops := [2]*big.Rat{apex, swing}
	var trades [2]chartseries.DiamondTrade
	long := row.Direction == "bull"
	diamond := &practiceDiamondOutcome{Variants: [2]practiceDiamondVariant{
		{Name: diamondStopNames[0], Stop: exactDecimal(apex)},
		{Name: diamondStopNames[1], Stop: exactDecimal(swing)},
	}}
	out := practiceOutcome{Result: practiceEvent{Key: "pending"}, Diamond: diamond}
	var entry, target *big.Rat
	var entered int
	var adverseMin, adverseMax [2]big.Rat
	markGap := func(at time.Time) {
		if out.Result.Key != "evaluation_complete" {
			out.Result = practiceEvent{"unavailable", at}
		}
		for j, trade := range trades {
			if diamond.Variants[j].InvalidRisk {
				continue
			}
			if trade.Half.State != "" && !trade.Half.Done() {
				diamond.Variants[j].Half += " · 이후 봉 자료 부족"
			}
		}
	}
	for i := start + 1; i <= start+n; i++ {
		bar := bars[i]
		open, oOK := new(big.Rat).SetString(bar.OpenS)
		high, hOK := new(big.Rat).SetString(bar.HighS)
		low, lOK := new(big.Rat).SetString(bar.LowS)
		closePrice, cOK := new(big.Rat).SetString(bar.CloseS)
		if !practiceConsecutive(row, bars[i-1], bar) || !bar.Known || bar.Partial || !oOK || !hOK || !lOK || !cOK {
			markGap(bar.At)
			return out
		}
		boundary := line.PriceAt(bar.At)
		if entry == nil {
			// The chart detector's breakout rule: once the right-hand lines cross,
			// a close beyond both sides has no direction, and a later one-sided
			// close can still enter.
			up := closePrice.Cmp(levels.UpperRight.PriceAt(bar.At)) > 0
			down := closePrice.Cmp(levels.LowerRight.PriceAt(bar.At)) < 0
			if up == down || up != long {
				continue
			}
			entry, entered = closePrice, i
			var second *big.Rat
			target, second = chartseries.DiamondTargets(entry, levels.Height, long)
			diamond.SecondTarget = exactDecimal(second)
			for j, stop := range stops {
				trades[j] = chartseries.NewDiamondTrade(entry, stop, levels.Height, long)
				diamond.Variants[j].InvalidRisk = trades[j].Full.State == chartseries.DiamondExitInvalidRisk
				diamond.Variants[j].Full = diamondExitText(trades[j].Full)
				diamond.Variants[j].Half = diamondExitText(trades[j].Half)
			}
			diamond.Entry = practiceEventText(practiceEvent{"filled", bar.End})
			diamond.EntryPrice, diamond.Target = exactDecimal(entry), exactDecimal(target)
			if diamond.Variants[0].InvalidRisk && diamond.Variants[1].InvalidRisk {
				out.Result = practiceEvent{"invalid_risk", bar.At}
				return out
			}
			continue
		}

		favorable, unfavorable := high, low
		if row.Direction == "bear" {
			favorable, unfavorable = low, high
		}
		for j, stop := range stops {
			v := &diamond.Variants[j]
			if v.InvalidRisk {
				continue
			}
			trade := &trades[j]
			trade.Observe(bar.At, open, high, low, closePrice)
			v.Full, v.Half = diamondExitText(trade.Full), diamondExitText(trade.Half)
			if v.Exit.Key != "" {
				continue
			}
			key := ""
			least, worst := unfavorable, unfavorable
			touch := low.Cmp(boundary) <= 0 && high.Cmp(boundary) >= 0
			stopped, reached := compare(unfavorable, stop) <= 0, compare(favorable, target) >= 0
			switch {
			case compare(open, stop) <= 0:
				key, least, worst, touch = "stopped", open, open, false
			case compare(open, target) >= 0:
				key, least, worst, touch = "target_first", open, open, false
			case stopped && reached:
				key, least, worst = "unresolved", open, stop
			case stopped:
				key, least, worst = "stopped", stop, stop
			case reached:
				key, least = "target_first", open
			}
			// On a target bar the adverse wick may come after exit.
			updateAdverse := func(maximum, price *big.Rat) {
				move := new(big.Rat).Sub(entry, price)
				if row.Direction == "bear" {
					move.Neg(move)
				}
				if move.Cmp(maximum) > 0 {
					maximum.Set(move)
				}
			}
			updateAdverse(&adverseMin[j], least)
			updateAdverse(&adverseMax[j], worst)
			v.Adverse, v.Bars = exactDecimal(&adverseMin[j]), i-entered
			if adverseMin[j].Cmp(&adverseMax[j]) != 0 {
				v.Adverse += "–" + exactDecimal(&adverseMax[j])
			}
			if touch && v.Retest == "" {
				switch {
				// From inside, price crosses a boundary below the target before reaching it.
				case key == "" || open.Cmp(boundary) == 0 || (key == "stopped" && compare(open, boundary) > 0 && compare(boundary, stop) > 0) ||
					(key == "target_first" && compare(open, boundary) < 0 && compare(boundary, target) < 0):
					v.Retest = "예"
				default:
					v.Retest = "순서 불명"
				}
			}
			if key != "" {
				v.Exit = practiceEventText(practiceEvent{key, bar.At})
			}
		}
		complete, halfDone := true, true
		for j := range trades {
			if diamond.Variants[j].InvalidRisk {
				continue
			}
			if diamond.Variants[j].Exit.Key == "" {
				complete = false
			}
			if !trades[j].Half.Done() {
				halfDone = false
			}
		}
		if complete {
			if out.Result.Key != "evaluation_complete" {
				out.Result = practiceEvent{"evaluation_complete", bar.At}
			}
			if halfDone {
				return out
			}
		}
	}
	if n < row.Deadline {
		if practiceDeadlineClosed(row, bars[start], cutoff) {
			markGap(time.Time{})
		} else {
			out.Provisional = n > 0
		}
	} else {
		last := bars[start+n].At
		for j := range diamond.Variants {
			if v := &diamond.Variants[j]; entry != nil && !v.InvalidRisk && v.Exit.Key == "" {
				v.Exit = practiceEventText(practiceEvent{"deadline_exit", last})
			}
		}
		if out.Result.Key != "evaluation_complete" {
			key := "deadline_exit"
			if entry == nil {
				key = "break_unfilled"
			}
			out.Result = practiceEvent{key, last}
		}
	}
	return out
}
