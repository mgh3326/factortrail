package riskreward

import "math/big"

// RealisedR validates entry and stop geometry, then returns signed exit R.
// A long earns exit-entry; a short earns entry-exit. Every input is an exact
// decimal string.
func RealisedR(entryText, stopText, exitText, side string) (*big.Rat, Reason) {
	entry, ok := PositiveDecimal(entryText)
	if !ok {
		return nil, InvalidEntry
	}
	stop, ok := PositiveDecimal(stopText)
	if !ok {
		return nil, InvalidStop
	}
	if side != "long" && side != "short" {
		return nil, InvalidSide
	}
	risk := new(big.Rat).Sub(entry, stop)
	if risk.Sign() == 0 {
		return nil, ZeroRisk
	}
	if (side == "long" && risk.Sign() < 0) || (side == "short" && risk.Sign() > 0) {
		return nil, WrongStopSide
	}
	risk.Abs(risk)
	exit, ok := PositiveDecimal(exitText)
	if !ok {
		return nil, InvalidTarget
	}
	result := new(big.Rat).Sub(exit, entry)
	if side == "short" {
		result.Neg(result)
	}
	return result.Quo(result, risk), ""
}

// Summarize returns exact realized-R metrics. Empty input has no summary.
func Summarize(values []*big.Rat) (Summary, bool) {
	if len(values) == 0 {
		return Summary{}, false
	}
	var wins, losses, count int
	winTotal, lossTotal := new(big.Rat), new(big.Rat)
	for _, r := range values {
		if r == nil {
			continue
		}
		count++
		switch r.Sign() {
		case 1:
			wins++
			winTotal.Add(winTotal, r)
		case -1:
			losses++
			lossTotal.Sub(lossTotal, r)
		}
	}
	if count == 0 {
		return Summary{}, false
	}
	winRate := new(big.Rat).SetFrac(big.NewInt(int64(wins)), big.NewInt(int64(count)))
	lossRate := new(big.Rat).SetFrac(big.NewInt(int64(losses)), big.NewInt(int64(count)))
	var avgWin, avgLoss *big.Rat
	if wins > 0 {
		avgWin = winTotal.Quo(winTotal, big.NewRat(int64(wins), 1))
	}
	if losses > 0 {
		avgLoss = lossTotal.Quo(lossTotal, big.NewRat(int64(losses), 1))
	}
	expectancy := new(big.Rat)
	if avgWin != nil {
		expectancy.Add(expectancy, new(big.Rat).Mul(winningPart(wins, count), avgWin))
	}
	if avgLoss != nil {
		expectancy.Sub(expectancy, new(big.Rat).Mul(lossRate, avgLoss))
	}
	return Summary{Count: count, WinRate: winRate, AverageWin: avgWin, AverageLoss: avgLoss, Expectancy: expectancy}, true
}

type Summary struct {
	Count                                        int
	WinRate, AverageWin, AverageLoss, Expectancy *big.Rat
}

func winningPart(wins, count int) *big.Rat {
	return new(big.Rat).SetFrac(big.NewInt(int64(wins)), big.NewInt(int64(count)))
}
