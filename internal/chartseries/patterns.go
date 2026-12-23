package chartseries

import (
	"math/big"
	"sort"
	"time"
)

// Chart pattern detection, rule pattern-v1 (hk 8985): double top, double
// bottom, cup & handle, diamonds, head and shoulders, and triangles, wedges
// and rectangles on the chart's confirmed pivots and closed bars.
//
// Everything is point in time: only bars closed at the evaluation time and
// pivots already confirmed at it are read, so the replay cursor gets the
// same answer as the live chart. Prices stay exact decimals (big.Rat);
// floats never enter the rule.
//
// A "closed bar" of the rule is one that ended at or before the evaluation
// time, is fully covered and has exact prices — the same usability the pivot
// rule requires. Any other bar is unknown: it never counts toward the cup's
// leg lengths and never decides a state.
//
// Anchors are consecutive same-kind confirmed pivots: a double top is a pair
// of highs with a confirmed low between, a double bottom the mirror, and a
// cup reuses a pair of highs as its rims. Anchors outside the visible window
// do not exist — Detect only reports visible pivots.
//
// Where the rule says nothing, event times are the deciding bar's open; the
// close-judged double-top confirmation carries that bar's close instead
// (the rule pins "time = that bar's close").

const PatternRule = "pattern-v1"

const (
	PatternDoubleTop               = "double_top"
	PatternDoubleBottom            = "double_bottom"
	PatternCup                     = "cup_handle"
	PatternDiamondTop              = "diamond_top"
	PatternDiamondBottom           = "diamond_bottom"
	PatternHeadAndShoulders        = "head_and_shoulders"
	PatternInverseHeadAndShoulders = "inverse_head_and_shoulders"

	PatternAscendingTriangle   = "ascending_triangle"
	PatternDescendingTriangle  = "descending_triangle"
	PatternSymmetricalTriangle = "symmetrical_triangle"
	PatternRisingWedge         = "rising_wedge"
	PatternFallingWedge        = "falling_wedge"
	PatternRectangle           = "rectangle"
	PatternFlag                = "flag"
	PatternPennant             = "pennant"
)

// pattern-v1 states. Rejected states mark a candidate that matched the shape
// anchors but failed a later gate.
const (
	PatBrokenUp      = "broken_up"
	PatBrokenDown    = "broken_down"
	PatTargetReached = "target_reached"

	PatForming   = "forming"
	PatTouched   = "touched"
	PatConfirmed = "confirmed"
	PatHeld      = "held"
	PatReclaimed = "reclaimed"
	PatInvalid   = "invalid"

	PatWaitingBreakout = "waiting_breakout"
	PatBreakTouch      = "break_touch"
	PatBreakClose      = "break_close"
	PatRetestFilled    = "retest_filled"
	PatRetestUnfilled  = "retest_unfilled"
	PatInvalidated     = "invalidated"
	PatStopped         = "stopped"
	PatLate            = "late"
	PatExpired         = "expired"
	PatMinHit          = "min_hit"
	PatMaxHit          = "max_hit"
	PatAmbiguous       = "ambiguous"

	PatRejectedTrend  = "rejected_prior_trend"
	PatRejectedV      = "rejected_v_shape"
	PatRejectedHandle = "rejected_handle_too_deep"
)

// pattern-v1 parameters — constants of the rule version, our choices, printed
// in the chart legend.
const (
	patMinLegBars = 5 // closed bars from each rim to the bottom and back
	patMinBottom  = 3 // closed bars whose low lies in the bottom quarter
)

var (
	patRimTolerance = big.NewRat(1, 5)  // rim/neck tolerance: 0.2 × depth
	patBottomPart   = big.NewRat(1, 4)  // bottom quarter of the cup depth
	patHandleMax    = big.NewRat(1, 2)  // handle ratio above 0.5 rejects
	patHandleRef    = big.NewRat(3, 10) // 0.3, displayed as a reference only
	patHalf         = big.NewRat(1, 2)
)

// Pattern is one detected (or rejected) pattern of one series.
type Pattern struct {
	Kind           string
	Rule           string
	Venue, Segment string

	// Anchors, in order: the two extremes/rims, the middle (neckline pivot
	// for the doubles, lowest low for the cup) and the handle low (cup only).
	FirstAt, MiddleAt, SecondAt, HandleAt time.Time
	First, Middle, Second, Handle         *big.Rat

	Neckline    *big.Rat // L for the doubles, R2 for the cup (entry line)
	Stop        *big.Rat // the handle low for cups; beyond the second extreme for doubles
	MinTarget   *big.Rat
	MaxTarget   *big.Rat
	HandleRatio *big.Rat // (R2−H)/D (cup with a handle)

	State   string
	StateAt time.Time // open of the bar that set the current state
	// FormedAt is when the pattern first exists: the second extreme's
	// confirmation for the doubles, the later of the rim and handle
	// confirmations for the cup (the rim alone when no handle exists yet).
	FormedAt time.Time
	// ConfirmedAt is the confirmation close for doubles and the breakout
	// close for diamonds and head and shoulders.
	ConfirmedAt time.Time
	TouchedAt   time.Time // first post-extreme bar touching the neckline (doubles)
	BreakAt     time.Time // cup entry 1 touch or breakout close, identified by bar open
	RetestAt    time.Time // first later bar back at or below the neckline (cup, entry 2)
	Retest      string    // "" | "pending" | "filled" | "unfilled"
	Rejected    string    // "" | rejected_v_shape | rejected_handle_too_deep

	// Volume is a label, never a gate: mean volume of the descent, the
	// recovery, the handle and the breakout bar (nil while unknown or not
	// reached). VolSeqOK is the rule's vol_sequence_ok ordering
	// descent < recovery > handle < breakout; VolUnknown is volume_unknown:
	// a bar in the reported ranges has no volume.
	Vol        [4]*big.Rat
	VolSeqOK   bool
	VolUnknown bool

	BreakUp          bool                // direction of a breakout, including terminal states
	Diamond          *DiamondPriceLevels // diamond only
	DiamondVolume    string
	DiamondEntry     *big.Rat
	DiamondTrades    *[2]DiamondTrade // apex and inner swing
	HeadAndShoulders *HeadAndShouldersLevels
	Continuation     *ContinuationLevels
	Lines            *LinePatternLevels // triangle, wedge or rectangle only
	Double           *DoubleShape
	PullbackAt       time.Time // first later bar touching the broken boundary
}

// CupLevels are the price levels pattern-v1 derives from cup anchors.
// Neckline is the right rim. Depth is measured from the lower rim to the
// cup bottom, as in the detector; the targets use that same depth.
type CupLevels struct {
	Neckline  *big.Rat
	Depth     *big.Rat
	MinTarget *big.Rat
	MaxTarget *big.Rat
}

// CupHandleLevels derives manual practice targets from the right neckline.
// It shares the detector’s depth and target-offset calculations.
func CupHandleLevels(rim1, rim2, bottom *big.Rat) (CupLevels, bool) {
	return cupHandleLevels(rim1, rim2, bottom, false)
}

func cupHandleLevels(rim1, rim2, bottom *big.Rat, useLowerRimForTargets bool) (CupLevels, bool) {
	if rim1 == nil || rim2 == nil || bottom == nil || rim1.Sign() <= 0 || rim2.Sign() <= 0 || bottom.Sign() <= 0 {
		return CupLevels{}, false
	}
	near := rim1
	if rim2.Cmp(near) < 0 {
		near = rim2
	}
	depth := new(big.Rat).Sub(near, bottom)
	if depth.Sign() <= 0 {
		return CupLevels{}, false
	}
	targetBase := rim2
	if useLowerRimForTargets {
		targetBase = near
	}
	minTarget := new(big.Rat).Mul(depth, patHalf)
	minTarget.Add(minTarget, targetBase)
	return CupLevels{
		Neckline:  new(big.Rat).Set(rim2),
		Depth:     depth,
		MinTarget: minTarget,
		MaxTarget: new(big.Rat).Add(targetBase, depth),
	}, true
}

// patBar is one closed, fully covered bar of a series.
type patBar struct {
	at, end                time.Time
	open, high, low, close *big.Rat
	vol                    *big.Rat // nil when the bar has no volume
	gapBefore              bool     // an expected bar before this bar is unusable or missing
}

// patPivot is a confirmed pivot placed on the usable bar list.
type patPivot struct {
	idx       int // index into the series' usable bars
	at        time.Time
	confirmed time.Time
	price     *big.Rat
}

func patRat(s string) *big.Rat {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil
	}
	return r
}

func patternBarsFollow(q Request, a, b Bar) bool {
	if Consecutive(q, a, b) || b.NoTradeGap {
		return true
	}
	return q.TF != "1d" && sessionRollover(q.Market, a.Segment, a.At, a.End, b.At)
}

// DetectPatterns applies pattern-v1 to the same bars and pivots the chart
// shows, evaluated at asOf.
func DetectPatterns(asOf time.Time, bars []Bar, pivots []Pivot) []Pattern {
	return (Request{AsOf: asOf}).DetectPatterns(bars, pivots)
}

// DetectPatterns applies pattern-v1 with the request's market calendar and timeframe.
func (q Request) DetectPatterns(bars []Bar, pivots []Pivot) []Pattern {
	return detectPatterns(q, bars, pivots, false)
}

// DetectPatternsIncludingRejected also reports double reversals missing a prior trend.
func DetectPatternsIncludingRejected(asOf time.Time, bars []Bar, pivots []Pivot) []Pattern {
	return detectPatterns(Request{AsOf: asOf}, bars, pivots, true)
}

func detectPatterns(q Request, bars []Bar, pivots []Pivot, includeRejected bool) []Pattern {
	source := make(map[seriesKey][]Bar)
	for _, b := range bars {
		key := seriesKey{b.Venue, b.Segment}
		source[key] = append(source[key], b)
	}
	series := make(map[seriesKey][]patBar, len(source))
	index := make(map[seriesKey]map[time.Time]int, len(source))
	for key, raw := range source {
		sort.SliceStable(raw, func(i, j int) bool { return raw[i].At.Before(raw[j].At) })
		var rows []patBar
		previousUsable := false
		for i, b := range raw {
			gap := i > 0 && (!previousUsable || !patternBarsFollow(q, raw[i-1], b))
			previousUsable = false
			if b.End.IsZero() || b.End.After(q.AsOf) || !b.Complete {
				continue
			}
			h, l, c := patRat(b.High), patRat(b.Low), patRat(b.Close)
			if h == nil || l == nil || c == nil {
				continue
			}
			open := patRat(b.Open)
			if open != nil && (open.Cmp(l) < 0 || open.Cmp(h) > 0) {
				open = nil
			}
			rows = append(rows, patBar{at: b.At, end: b.End, open: open, high: h, low: l, close: c,
				vol: patRat(b.Volume), gapBefore: gap})
			previousUsable = true
		}
		if len(rows) == 0 {
			continue
		}
		series[key] = rows
		idx := make(map[time.Time]int, len(rows))
		for i, b := range rows {
			idx[b.at] = i
		}
		index[key] = idx
	}
	highs := make(map[seriesKey][]patPivot)
	lows := make(map[seriesKey][]patPivot)
	for _, p := range pivots {
		if p.ConfirmedAt.IsZero() || p.ConfirmedAt.After(q.AsOf) {
			continue // provisional or not yet confirmed
		}
		price := patRat(p.Price)
		key := seriesKey{p.Venue, p.Segment}
		idx, ok := index[key][p.At]
		if price == nil || !ok {
			continue
		}
		pp := patPivot{idx: idx, at: p.At, confirmed: p.ConfirmedAt, price: price}
		switch p.Kind {
		case "high":
			highs[key] = append(highs[key], pp)
		case "low":
			lows[key] = append(lows[key], pp)
		}
	}
	var out []Pattern
	for key, rows := range series {
		hs, ls := highs[key], lows[key]
		sort.SliceStable(hs, func(i, j int) bool { return hs[i].idx < hs[j].idx })
		sort.SliceStable(ls, func(i, j int) bool { return ls[i].idx < ls[j].idx })
		for i := 0; i+1 < len(hs); i++ {
			if p, ok := doublePattern(rows, hs[i], hs[i+1], hs, ls, true); ok && (p.Rejected == "" || includeRejected) {
				p.Venue, p.Segment = key.venue, key.segment
				out = append(out, p)
			}
			if p, ok := cupHandle(rows, hs[i], hs[i+1], ls); ok {
				p.Venue, p.Segment = key.venue, key.segment
				out = append(out, p)
			}
		}
		for i := 0; i+1 < len(ls); i++ {
			if p, ok := doublePattern(rows, ls[i], ls[i+1], ls, hs, false); ok && (p.Rejected == "" || includeRejected) {
				p.Venue, p.Segment = key.venue, key.segment
				out = append(out, p)
			}
		}
		for _, p := range diamondPatterns(rows, hs, ls) {
			p.Venue, p.Segment = key.venue, key.segment
			out = append(out, p)
		}
		for _, p := range linePatterns(rows, hs, ls) {
			p.Venue, p.Segment = key.venue, key.segment
			out = append(out, p)
		}
		for _, p := range continuationPatterns(rows) {
			p.Venue, p.Segment = key.venue, key.segment
			out = append(out, p)
		}
		for _, up := range []bool{false, true} {
			extremes, troughs := hs, ls
			if up {
				extremes, troughs = ls, hs
			}
			for _, p := range headAndShouldersPatterns(rows, extremes, troughs, up) {
				p.Venue, p.Segment = key.venue, key.segment
				out = append(out, p)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.SecondAt.Equal(b.SecondAt) {
			return a.SecondAt.Before(b.SecondAt)
		}
		if !a.FirstAt.Equal(b.FirstAt) {
			return a.FirstAt.Before(b.FirstAt)
		}
		return a.Kind < b.Kind
	})
	return out
}

// extremePivot is the lowest (top) or highest (bottom) pivot strictly between
// two bar indexes; a tie takes the later one — the neckline anchor of a
// double pattern.
func extremePivot(list []patPivot, after, before int, lowest bool) (patPivot, bool) {
	var best patPivot
	found := false
	for _, p := range list {
		if p.idx <= after || p.idx >= before {
			continue
		}
		c := 0
		if found {
			c = p.price.Cmp(best.price)
		}
		if !found || (lowest && c <= 0) || (!lowest && c >= 0) {
			best, found = p, true
		}
	}
	return best, found
}

// doublePattern is the double top (top) and double bottom rule. For a top the
// neckline is the lowest confirmed low between the two highs and a break is a
// close below it; the bottom is the mirror.
func doublePattern(bars []patBar, e1, e2 patPivot, extremes, mids []patPivot, top bool) (Pattern, bool) {
	neck, ok := extremePivot(mids, e1.idx, e2.idx, top)
	if !ok {
		return Pattern{}, false
	}
	// Require a confirmed intervening swing, then use the actual bar
	// extreme for the neckline even if it differs from that pivot.
	neck.price = bars[neck.idx].high
	if top {
		neck.price = bars[neck.idx].low
	}
	for k := e1.idx + 1; k < e2.idx; k++ {
		price := bars[k].high
		if top {
			price = bars[k].low
		}
		if doubleDistance(price, neck.price, top).Sign() > 0 {
			neck.idx, neck.at, neck.price = k, bars[k].at, price
		}
	}
	near, far := e1.price, e2.price
	if near.Cmp(far) > 0 {
		near, far = far, near
	}
	var depth *big.Rat
	if top {
		depth = new(big.Rat).Sub(near, neck.price) // min(H1,H2) − L
	} else {
		depth = new(big.Rat).Sub(neck.price, far) // H − max(L1,L2)
	}
	if depth.Sign() <= 0 {
		return Pattern{}, false
	}
	diff := new(big.Rat).Sub(e1.price, e2.price)
	diff.Abs(diff)
	if diff.Cmp(new(big.Rat).Mul(depth, patRimTolerance)) > 0 {
		return Pattern{}, false
	}
	kind := PatternDoubleBottom
	if top {
		kind = PatternDoubleTop
	}
	p := Pattern{
		Kind: kind, Rule: PatternRule,
		FirstAt: e1.at, MiddleAt: neck.at, SecondAt: e2.at,
		First: e1.price, Middle: neck.price, Second: e2.price,
		Neckline: neck.price, State: PatForming, FormedAt: latestTime(e2.confirmed, neck.confirmed), BreakUp: !top,
	}
	levels, ok := DoubleLevels(p.First, p.Neckline, p.Second, top)
	if !ok {
		return Pattern{}, false
	}
	p.Stop, p.MinTarget, p.MaxTarget = levels.Stop, levels.MinTarget, levels.MaxTarget
	ownTrend, ownAt := diamondTrend(extremes, e1.idx)
	otherTrend, otherAt := diamondTrend(mids, e1.idx)
	want := -1
	if top {
		want = 1
	}
	if ownTrend != want || otherTrend != want {
		p.Rejected, p.State = PatRejectedTrend, PatRejectedTrend
		return p, true
	}
	p.FormedAt = latestTime(p.FormedAt, latestTime(ownAt, otherAt))
	p.Double = doubleShape(bars, mids, e1, neck, e2, levels.Height, top)
	// A close beyond both extremes invalidates the shape. Preserve any
	// earlier confirmation and retest evidence when the state later fails.
	invalidIdx := len(bars)
	for k := e1.idx + 1; k < len(bars); k++ {
		if (top && bars[k].close.Cmp(far) > 0) || (!top && bars[k].close.Cmp(near) < 0) {
			invalidIdx = k
			break
		}
	}
	// State walk: the second extreme's confirmation forms the pattern, so
	// only bars closed after it decide a state. A touch is a wick at the
	// neckline without a close beyond it; the first close beyond it confirms
	// and the next closed bar decides held or reclaimed.
	confirmIdx := -1
	for k := e2.idx + 1; k < invalidIdx; k++ {
		b := bars[k]
		if !b.end.After(p.FormedAt) {
			continue
		}
		wick, through := b.low.Cmp(neck.price) <= 0, b.close.Cmp(neck.price) < 0
		if !top {
			wick, through = b.high.Cmp(neck.price) >= 0, b.close.Cmp(neck.price) > 0
		}
		if wick && p.TouchedAt.IsZero() {
			p.TouchedAt = b.at
		}
		if through {
			p.State, p.StateAt, p.ConfirmedAt, confirmIdx = PatConfirmed, b.at, b.end, k
			p.BreakAt = b.at
			break
		}
		if wick {
			p.State, p.StateAt = PatTouched, b.at
		}
	}
	if confirmIdx >= 0 {
		p.Retest = "pending"
		for k := confirmIdx + 1; k < invalidIdx && k <= confirmIdx+DoubleRetestBars; k++ {
			next := bars[k]
			if k == confirmIdx+1 {
				p.State, p.StateAt = PatReclaimed, next.at
				if doubleDistance(next.close, neck.price, top).Sign() > 0 {
					p.State = PatHeld
				}
			}
			price := next.low
			if top {
				price = next.high
			}
			if doubleDistance(price, neck.price, top).Sign() < 0 {
				p.PullbackAt, p.RetestAt, p.Retest = next.at, next.at, "filled"
				break
			}
			if k == confirmIdx+DoubleRetestBars {
				p.Retest = "unfilled"
			}
		}
	}
	if invalidIdx < len(bars) {
		p.State, p.StateAt = PatInvalid, bars[invalidIdx].at
		if p.Retest == "pending" {
			p.Retest = "unfilled"
		}
	}
	return p, true
}

// cupHandle is the cup & handle rule on a pair of confirmed highs as rims.
func cupHandle(bars []patBar, r1, r2 patPivot, lows []patPivot) (Pattern, bool) {
	p := Pattern{
		Kind: PatternCup, Rule: PatternRule,
		FirstAt: r1.at, SecondAt: r2.at, First: r1.price, Second: r2.price,
		Neckline: r2.price, State: PatWaitingBreakout, FormedAt: r2.confirmed,
	}
	// Bottom: the lowest low strictly between the rims (the earliest on a
	// tie); its bar splits the descent from the recovery.
	bIdx := -1
	for k := r1.idx + 1; k < r2.idx; k++ {
		if bIdx < 0 || bars[k].low.Cmp(bars[bIdx].low) < 0 {
			bIdx = k
		}
	}
	var levels CupLevels
	if bIdx >= 0 {
		p.MiddleAt, p.Middle = bars[bIdx].at, bars[bIdx].low
		// Keep the detector’s existing targets for unequal rims.
		levels, _ = cupHandleLevels(r1.price, r2.price, bars[bIdx].low, true)
	}
	depth := levels.Depth
	if depth == nil {
		// No interior bar or no measurable depth: no bowl shape at all.
		p.State, p.Rejected = PatRejectedV, PatRejectedV
		return p, true
	}
	diff := new(big.Rat).Sub(r1.price, r2.price)
	diff.Abs(diff)
	if diff.Cmp(new(big.Rat).Mul(depth, patRimTolerance)) > 0 {
		return Pattern{}, false // rims too far apart: not this cup
	}
	// U, not V: at least five closed bars on each leg and at least three
	// closed bars with a low in the bottom quarter of the depth.
	count := func(from, to int) int {
		n := 0
		for k := from + 1; k <= to; k++ {
			n++
		}
		return n
	}
	floor := new(big.Rat).Mul(depth, patBottomPart)
	floor.Add(floor, bars[bIdx].low)
	bottom := 0
	for k := r1.idx + 1; k < r2.idx; k++ {
		if bars[k].low.Cmp(floor) <= 0 {
			bottom++
		}
	}
	if count(r1.idx, bIdx) < patMinLegBars || count(bIdx, r2.idx) < patMinLegBars || bottom < patMinBottom {
		p.State, p.Rejected = PatRejectedV, PatRejectedV
		return p, true
	}
	p.MinTarget = levels.MinTarget
	p.MaxTarget = levels.MaxTarget

	// The handle is the first confirmed pivot low after the right rim and
	// before any close above it; it is fixed once set — a later deeper low
	// does not deepen the handle, it invalidates the pattern.
	closeAbove := len(bars)
	for k := r2.idx + 1; k < len(bars); k++ {
		if bars[k].close.Cmp(r2.price) > 0 {
			closeAbove = k
			break
		}
	}
	var handle *patPivot
	for i, h := range lows {
		if h.idx <= r2.idx {
			continue
		}
		if h.idx >= closeAbove {
			break
		}
		handle = &lows[i]
		break
	}
	start := r2.idx
	if handle != nil {
		p.HandleAt, p.Handle, p.Stop = handle.at, handle.price, handle.price
		p.HandleRatio = new(big.Rat).Sub(r2.price, handle.price)
		p.HandleRatio.Quo(p.HandleRatio, depth)
		if p.HandleRatio.Cmp(patHandleMax) > 0 {
			p.State, p.Rejected = PatRejectedHandle, PatRejectedHandle
			return p, true
		}
		if handle.confirmed.After(p.FormedAt) {
			p.FormedAt = handle.confirmed
		}
		start = handle.idx
	}
	p.volReport(bars, r1.idx, bIdx, r2.idx, handle)
	p.walkCup(bars, r2.price, handle, start)
	return p, true
}

// volReport fills the mean volumes of the four named ranges. The breakout
// mean stays nil until a bar breaks above the neckline; vol_sequence_ok
// needs all four means.
func (p *Pattern) volReport(bars []patBar, r1, bIdx, r2 int, handle *patPivot) {
	mean := func(from, to int) *big.Rat {
		sum, n := new(big.Rat), int64(0)
		for k := from + 1; k <= to; k++ {
			if bars[k].vol == nil {
				p.VolUnknown = true
				continue
			}
			sum.Add(sum, bars[k].vol)
			n++
		}
		if n == 0 {
			return nil
		}
		return sum.Quo(sum, big.NewRat(n, 1))
	}
	p.Vol[0] = mean(r1, bIdx)
	p.Vol[1] = mean(bIdx, r2)
	if handle != nil {
		p.Vol[2] = mean(r2, handle.idx)
	}
}

// walkCup applies the closed bars after the handle (after the right rim when
// no handle exists) in order. Terminal states end the walk. Only the bar's
// own extremes decide wick events; same-bar ordering is never guessed: a bar
// that reaches both the stop and a target is ambiguous, and so is the first
// break bar when it also breaches the handle low.
func (p *Pattern) walkCup(bars []patBar, neck *big.Rat, handle *patPivot, start int) {
	rank := func(state string) int {
		switch state {
		case PatBreakTouch:
			return 1
		case PatBreakClose:
			return 2
		case PatRetestFilled, PatRetestUnfilled:
			return 3
		case PatMinHit:
			return 4
		case PatMaxHit:
			return 5
		}
		return 0
	}
	set := func(state string, at time.Time) {
		if rank(state) >= rank(p.State) {
			p.State, p.StateAt = state, at
		}
	}
	breakIdx := -1
	targetSeen := false
	finish := func() {
		if breakIdx >= 0 && p.Retest == "" {
			p.Retest = "unfilled" // a target came first or the window ended
		}
		if p.Vol[0] != nil && p.Vol[1] != nil && p.Vol[2] != nil && p.Vol[3] != nil {
			p.VolSeqOK = p.Vol[0].Cmp(p.Vol[1]) < 0 && p.Vol[1].Cmp(p.Vol[2]) > 0 && p.Vol[2].Cmp(p.Vol[3]) < 0
		}
	}
	for k := start + 1; k < len(bars); k++ {
		b := bars[k]
		if !b.end.After(p.FormedAt) {
			continue // closed at or before the pattern formed
		}
		touch := b.high.Cmp(neck) > 0
		stop := handle != nil && b.low.Cmp(handle.price) < 0
		hitMin := b.high.Cmp(p.MinTarget) >= 0
		hitMax := b.high.Cmp(p.MaxTarget) >= 0
		if breakIdx < 0 {
			switch {
			case touch && stop:
				// The first break bar also breaches the handle low: the order
				// inside the bar is unknowable, so it is ambiguous.
				p.State, p.StateAt = PatAmbiguous, b.at
				finish()
				return
			case stop:
				p.State, p.StateAt = PatInvalidated, b.at
				return
			case !touch:
				continue
			}
			breakIdx, p.BreakAt = k, b.at
			p.Vol[3] = b.vol
			if b.vol == nil {
				p.VolUnknown = true
			}
			set(PatBreakTouch, b.at)
		}
		// Entry 2 fills on a later bar back at the neckline — unless a target
		// was reached on an earlier bar (the retest is then unfilled). The
		// fill is judged before the stop so a bar that retests and keeps
		// falling still counts as a retest.
		if p.Retest == "" && !targetSeen && k > breakIdx && b.low.Cmp(neck) <= 0 {
			p.Retest, p.RetestAt = "filled", b.at
		}
		switch {
		case stop && (hitMin || hitMax):
			p.State, p.StateAt = PatAmbiguous, b.at
			finish()
			return
		case stop:
			p.State, p.StateAt = PatStopped, b.at
			finish()
			return
		case hitMax:
			p.State, p.StateAt = PatMaxHit, b.at
			finish()
			return
		}
		if p.Retest == "filled" {
			set(PatRetestFilled, p.RetestAt)
		}
		if b.close.Cmp(neck) > 0 {
			set(PatBreakClose, b.at)
		}
		if hitMin {
			targetSeen = true
			set(PatMinHit, b.at)
		}
	}
	if breakIdx < 0 {
		return
	}
	// The retest is unfilled once a target came first or post-break bars ran
	// without one; while the breakout bar is still the last bar it is
	// pending.
	if p.Retest == "" {
		if targetSeen || breakIdx+1 < len(bars) {
			p.Retest = "unfilled"
		} else {
			p.Retest = "pending"
		}
	}
	if p.Retest == "unfilled" {
		set(PatRetestUnfilled, bars[len(bars)-1].at)
	}
	finish()
}
