package chartapi

import (
	"math/big"
	"time"
)

// Fold is the one bar of [open, open+step) made of the sourceStep bars that
// answers holds by their opens. It is the rule every reader of a folded bar
// uses, so what a page draws is what a writer can cite:
//
//   - a part whose read failed makes the bar's Err that error;
//   - a part that is absent, Incomplete or without a valid price range makes
//     the bar Incomplete;
//   - a part without a trade adds nothing, and a bar of only such parts is
//     NoTrade.
//
// Prices keep the text of the part they come from. Volume is not folded.
func Fold(open time.Time, step, sourceStep time.Duration, answers map[time.Time]Answer) Answer {
	out := Answer{Open: open, Outcome: Incomplete}
	if sourceStep <= 0 {
		return out
	}
	bar := Bucket{OpenAt: open, CloseAt: open.Add(step)}
	var high, low *big.Rat
	for at := open; at.Before(open.Add(step)); at = at.Add(sourceStep) {
		part, ok := answers[at]
		switch {
		case part.Err != nil:
			out.Err = part.Err
			return out
		case !ok || part.Outcome != Confirmed && part.Outcome != NoTrade:
			return out
		case part.Outcome == NoTrade:
			continue
		}
		h, haveHigh := new(big.Rat).SetString(part.Bar.High)
		l, haveLow := new(big.Rat).SetString(part.Bar.Low)
		if !haveHigh || !haveLow || l.Cmp(h) > 0 {
			return out
		}
		if high == nil {
			bar.Open = part.Bar.Open
		}
		if high == nil || h.Cmp(high) > 0 {
			high, bar.High = h, part.Bar.High
		}
		if low == nil || l.Cmp(low) < 0 {
			low, bar.Low = l, part.Bar.Low
		}
		bar.Close = part.Bar.Close
	}
	if high == nil {
		out.Outcome = NoTrade
		return out
	}
	out.Outcome, out.Bar = Confirmed, bar
	return out
}
