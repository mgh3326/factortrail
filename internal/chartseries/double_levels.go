package chartseries

import "math/big"

const (
	DoubleAdam      = "adam"
	DoubleEve       = "eve"
	DoubleAmbiguous = "ambiguous"

	DoubleRetestBars = 10
)

type DoublePriceLevels struct {
	Height, Stop, MinTarget, MaxTarget *big.Rat
}

// DoubleLevels derives the same prices for a detected or manually marked pair.
// The stop buffer is one percent of the pattern height so the stop is strictly
// beyond the second extreme without requiring an instrument tick size.
func DoubleLevels(first, neck, second *big.Rat, top bool) (DoublePriceLevels, bool) {
	if first == nil || neck == nil || second == nil || first.Sign() <= 0 || neck.Sign() <= 0 || second.Sign() <= 0 {
		return DoublePriceLevels{}, false
	}
	firstDepth := doubleDistance(neck, first, top)
	secondDepth := doubleDistance(neck, second, top)
	if firstDepth.Sign() <= 0 || secondDepth.Sign() <= 0 {
		return DoublePriceLevels{}, false
	}
	height := firstDepth
	if secondDepth.Cmp(height) > 0 {
		height = secondDepth
	}
	move := func(base, distance *big.Rat) *big.Rat {
		if top {
			return new(big.Rat).Sub(base, distance)
		}
		return new(big.Rat).Add(base, distance)
	}
	stopBuffer := new(big.Rat).Quo(height, big.NewRat(-100, 1))
	return DoublePriceLevels{
		Height:    height,
		Stop:      move(second, stopBuffer),
		MinTarget: move(neck, new(big.Rat).Mul(height, patHalf)),
		MaxTarget: move(neck, height),
	}, true
}

func doubleDistance(neck, extreme *big.Rat, top bool) *big.Rat {
	if top {
		return new(big.Rat).Sub(extreme, neck)
	}
	return new(big.Rat).Sub(neck, extreme)
}

func doubleSwingShape(near, width int) string {
	switch {
	case width > 0 && near <= 3 && near*5 <= width:
		return DoubleAdam
	case near >= 6 && near*20 >= width*7:
		return DoubleEve
	default:
		return DoubleAmbiguous
	}
}

func doubleCombination(first, second string) string {
	if first == DoubleAmbiguous || second == DoubleAmbiguous {
		return DoubleAmbiguous
	}
	return first + "_" + second
}
