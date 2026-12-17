package board

import (
	"math/big"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/topdown"
)

// Everything here is pure: prices are exact decimals (big.Rat), never floats,
// and bars are addressed by slot index (the chart's x position), so a line
// price at a later bar is linear in that index (hk 8842).

const channelRule = "channel-v1"

const (
	channelValid      = "valid"
	channelInvalid    = "invalid"
	channelUnverified = "unverified"
)

// exactPrice parses a provider decimal string without float conversion.
func exactPrice(s string) (*big.Rat, bool) { return topdown.ExactPrice(s) }

// ratString prints r with at most 8 decimals and no trailing zeros.
func ratString(r *big.Rat) string {
	s := r.FloatString(8)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

// pivotPoint is a confirmed pivot placed on the slot axis.
type pivotPoint struct {
	Idx   int
	High  bool
	Price *big.Rat
}

// priceLine is price = P0 + Slope*(idx-Idx0).
type priceLine struct {
	Idx0  int
	P0    *big.Rat
	Slope *big.Rat
}

func (l priceLine) At(idx int) *big.Rat {
	d := new(big.Rat).Mul(l.Slope, big.NewRat(int64(idx-l.Idx0), 1))
	return d.Add(d, l.P0)
}

// channel is two parallel lines. First/Last are the slot indexes of the
// earliest and latest pivot it uses.
type channel struct {
	Upper, Lower priceLine
	Rising       bool
	LastHigh     bool
	First, Last  int
	Basis        string // "고점 2·저점 1" or "저점 2·고점 1"
}

// channelV1 is rule channel-v1, from confirmed pivots in the visible window:
//
//	A. the two most recent confirmed highs (h1 before h2) with different
//	   prices: the upper line runs through them (descending or ascending); the
//	   lower line is parallel through the lowest confirmed low strictly between
//	   them (a tie takes the later low).
//	B. the mirror: the two most recent confirmed lows (l1 before l2) with l2
//	   above l1 (rising); the lower line runs through them; the upper line is
//	   parallel through the highest confirmed high strictly between them (a
//	   tie takes the later high).
//
// Equal prices make a flat line, which is neither descending nor ascending,
// so that pair gives no channel. When A and B both exist, the one whose latest
// pivot is newer wins; a tie takes A. With neither, ok is false.
func channelV1(pivots []pivotPoint) (channel, bool) {
	var highs, lows []pivotPoint
	for _, p := range pivots {
		if p.Price == nil {
			continue
		}
		if p.High {
			highs = insertByIdx(highs, p)
		} else {
			lows = insertByIdx(lows, p)
		}
	}
	var cands []channel
	if len(highs) >= 2 {
		h1, h2 := highs[len(highs)-2], highs[len(highs)-1]
		if h1.Price.Cmp(h2.Price) != 0 {
			if low, ok := extreme(lows, h1.Idx, h2.Idx, false); ok {
				slope := slopeOf(h1, h2)
				cands = append(cands, channel{
					Upper:  priceLine{h1.Idx, h1.Price, slope},
					Lower:  priceLine{low.Idx, low.Price, slope},
					Rising: slope.Sign() > 0, LastHigh: true, First: h1.Idx, Last: h2.Idx, Basis: "고점 2·저점 1",
				})
			}
		}
	}
	if len(lows) >= 2 {
		l1, l2 := lows[len(lows)-2], lows[len(lows)-1]
		if l2.Price.Cmp(l1.Price) > 0 {
			if high, ok := extreme(highs, l1.Idx, l2.Idx, true); ok {
				slope := slopeOf(l1, l2)
				cands = append(cands, channel{
					Upper:  priceLine{high.Idx, high.Price, slope},
					Lower:  priceLine{l1.Idx, l1.Price, slope},
					Rising: true, First: l1.Idx, Last: l2.Idx, Basis: "저점 2·고점 1",
				})
			}
		}
	}
	switch len(cands) {
	case 0:
		return channel{}, false
	case 1:
		return cands[0], true
	}
	a, b := cands[0], cands[1]
	if b.Last > a.Last {
		return b, true
	}
	return a, true
}

// validity checks wick extremes from the first through the third touch.
// A missing bar prevents confirmation, but a known breach proves invalidity.
func (c channel) validity(bars []slotBar) string {
	if c.Upper.At(c.First).Cmp(c.Lower.At(c.First)) <= 0 {
		return channelInvalid
	}
	state := channelValid
	for i := c.First; i <= c.Last; i++ {
		bar := bars[i]
		if i > c.First && bar.GapBefore {
			state = channelUnverified
		}
		if !bar.Known || !bar.Closed {
			state = channelUnverified
			continue
		}
		if bar.High.Cmp(c.Upper.At(i)) > 0 || bar.Low.Cmp(c.Lower.At(i)) < 0 {
			return channelInvalid
		}
	}
	return state
}

func insertByIdx(list []pivotPoint, p pivotPoint) []pivotPoint {
	for i, q := range list {
		if q.Idx == p.Idx {
			return list // one pivot per bar and kind
		}
		if q.Idx > p.Idx {
			list = append(list, pivotPoint{})
			copy(list[i+1:], list[i:])
			list[i] = p
			return list
		}
	}
	return append(list, p)
}

func slopeOf(a, b pivotPoint) *big.Rat {
	s := new(big.Rat).Sub(b.Price, a.Price)
	return s.Quo(s, big.NewRat(int64(b.Idx-a.Idx), 1))
}

// extreme is the lowest (or highest) pivot strictly between two slots; a tie
// takes the later one.
func extreme(list []pivotPoint, after, before int, highest bool) (pivotPoint, bool) {
	var best pivotPoint
	found := false
	for _, p := range list {
		if p.Idx <= after || p.Idx >= before {
			continue
		}
		c := 0
		if found {
			c = p.Price.Cmp(best.Price)
		}
		if !found || (highest && c >= 0) || (!highest && c <= 0) {
			best, found = p, true
		}
	}
	return best, found
}

// barClose is one slot's close for status. Close is nil when the bar is
// missing, has no prices, or is only partly covered by stored minutes: such a
// bar is unknown and never counted above or below.
type barClose struct {
	Idx   int
	At    time.Time
	Close *big.Rat
}

// Closing-side words.
const (
	sideAbove   = "위"
	sideBelow   = "아래"
	sideEqual   = "같음"
	sideUnknown = "불명"
)

func sideOf(close, line *big.Rat) string {
	switch close.Cmp(line) {
	case 1:
		return sideAbove
	case -1:
		return sideBelow
	}
	return sideEqual
}

// lineState is the status of one line against closed bars.
type lineState struct {
	Price      *big.Rat // line price at the latest closed bar; nil without one
	Latest     barClose // latest closed bar (Close nil = unknown)
	HaveLatest bool
	Side       string // sideAbove | sideBelow | sideEqual | sideUnknown
	Crossed    bool
	CrossAt    time.Time
	Reentered  bool
	ReenterAt  time.Time
	Unknown    int    // closed bars after start that could not be judged
	Forming    string // sideAbove | sideBelow | sideEqual | sideUnknown, or "" when no bar is forming
}

// lineStatus judges line (kind high: a breakout is a close above it; low: a
// close below it) against closed bars in ascending slot order. Only bars after
// slot start count for the crossing. A close equal to the line is not beyond
// it, so it is "같음" and does not count as a breakout; after a breakout it
// does count as back inside. forming is the bar still open (never a close);
// nil means no bar is forming.
func lineStatus(line func(int) *big.Rat, high bool, start int, closed []barClose, forming *barClose) lineState {
	var st lineState
	st.Side = sideUnknown
	beyond := func(c, p *big.Rat) bool {
		if high {
			return c.Cmp(p) > 0
		}
		return c.Cmp(p) < 0
	}
	if n := len(closed); n > 0 {
		st.Latest, st.HaveLatest = closed[n-1], true
		st.Price = line(st.Latest.Idx)
		if st.Latest.Close != nil {
			st.Side = sideOf(st.Latest.Close, st.Price)
		}
	}
	for _, bar := range closed {
		if bar.Idx <= start {
			continue
		}
		if bar.Close == nil {
			st.Unknown++
			continue
		}
		out := beyond(bar.Close, line(bar.Idx))
		switch {
		case !st.Crossed && out:
			st.Crossed, st.CrossAt = true, bar.At
		case st.Crossed && !st.Reentered && !out:
			st.Reentered, st.ReenterAt = true, bar.At
		}
	}
	if forming != nil {
		st.Forming = sideUnknown
		if forming.Close != nil {
			st.Forming = sideOf(forming.Close, line(forming.Idx))
		}
	}
	return st
}
