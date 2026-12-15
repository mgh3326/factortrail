package chartseries

import (
	"math/big"
	"sort"
	"time"
)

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

// DoubleSwing describes a classified extreme and the near-extreme price band.
type DoubleSwing struct {
	Shape    string
	From, To time.Time
	Band     *big.Rat
}

type DoubleShape struct {
	First, Second DoubleSwing
	Combination   string
}

func doubleShape(bars []patBar, opposite []patPivot, first, neck, second patPivot, height *big.Rat, top bool) *DoubleShape {
	left := sort.Search(len(opposite), func(i int) bool { return opposite[i].idx >= first.idx })
	right := sort.Search(len(opposite), func(i int) bool { return opposite[i].idx > second.idx })
	end := len(bars) - 1
	if right < len(opposite) {
		end = opposite[right].idx
	}
	quarter := new(big.Rat).Mul(height, patBottomPart)
	swing := func(from, to int, extreme *big.Rat) DoubleSwing {
		band := new(big.Rat).Add(extreme, quarter)
		if top {
			band.Sub(extreme, quarter)
		}
		count := 0
		for _, bar := range bars[from : to+1] {
			price := bar.low
			if top {
				price = bar.high
			}
			distance := doubleDistance(price, extreme, top)
			if distance.Sign() >= 0 && distance.Cmp(quarter) <= 0 {
				count++
			}
		}
		return DoubleSwing{Shape: doubleSwingShape(count, to-from+1), From: bars[from].at, To: bars[to].at, Band: band}
	}
	firstSwing := swing(opposite[left-1].idx+1, neck.idx-1, first.price)
	// End the recovery at its next opposite pivot or first neckline touch.
	// With neither available, the right swing grows as the chart advances.
	for k := second.idx + 1; k <= end; k++ {
		price := bars[k].high
		if top {
			price = bars[k].low
		}
		if doubleDistance(price, neck.price, top).Sign() >= 0 {
			end = k - 1
			break
		}
	}
	secondSwing := swing(neck.idx+1, end, second.price)
	return &DoubleShape{First: firstSwing, Second: secondSwing, Combination: doubleCombination(firstSwing.Shape, secondSwing.Shape)}
}
