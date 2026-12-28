// Package tradeplanscore scores stored virtual trade plans against bars, at
// read time. Nothing is stored and nothing runs on a schedule: every call
// reads the bars again, so a score is never older than its bars.
//
// A plan is replayed over the closed bars that open at or after its
// published_at (never a bar that was already running when it was made public),
// up to its expiry or now, whichever is earlier. The replay stops at the first
// bar that decides the outcome. A bar that is missing, stored without prices
// or only partly covered before that point makes the plan unknown: a gap is
// never read as a loss.
//
// Rules, in the order a bar is judged:
//
//   - Entry price: touch fills at the zone edge, a long's entry_high and a
//     short's entry_low (gaps through the zone are not modelled); close_back
//     fills at the confirming bar's close, and risk, R and the moved stop all
//     use that price. A close at or beyond the first target leaves no trade:
//     not_triggered.
//   - touch: the first bar whose range overlaps the zone fills the plan. That
//     bar cannot be ordered inside itself, so it decides only what it proves:
//     it reaching the stop alone is a stop, reaching the stop and a target is
//     ambiguous, and reaching only a target is not credited (the high may
//     have come before the fill); the plan stays open.
//   - close_back: a bar that touches the zone, or a later bar, that closes
//     beyond the zone edge on the favourable side (a long: above entry_high; a
//     short: below entry_low) fills the plan at that bar's close; judging
//     starts with the next bar. A bar that reaches the stop after the zone was
//     touched and before the fill voids the plan (not_triggered).
//   - After the fill a bar that reaches the stop and the next target is
//     ambiguous (no R, counted apart); the stop alone is stopped; targets alone
//     are hit, several in one bar if the high reaches them all.
//   - Without a partial rule the whole position leaves at the last target. With
//     half_at_t1_then_stop_to_entry half leaves at the first target and the
//     stop of the rest moves to the entry price from the next bar on; the rest
//     leaves at the last target, or stays open when there is only one.
//   - At expiry an open position is marked to the close of the last bar.
//
// Ladder (hk 8863): a plan with an entry ladder (touch rule only) has limit
// levels, each with a weight, instead of one fill at the zone edge. A level
// fills at its own price on the first bar that trades through it (a long's low
// at or below it, a short's high at or above it; the first fill also needs the
// bar to overlap the zone, as the single zone does). A bar that fills a level
// is judged like the single zone's fill bar: it decides only a stop or an
// ambiguity, a target in it is not credited. Levels not reached stay unfilled
// and count 0. The entry price is the weight-averaged price of the filled
// levels, risk and R are measured from that average on the filled part (R is
// not scaled by the filled weight, which is reported beside it), and
// half_at_t1_then_stop_to_entry moves the stop to the average of what was
// filled at the first target. A deeper level the stop would reach first does
// not fill once the stop has moved.
//
// R = (exit - entry) / (entry - stop) for a long, mirrored for a short; with a
// partial rule it is the half-weighted sum of both legs. The short side is
// scored by negating every price and applying the long rules.
package tradeplanscore

import (
	"math/big"
	"sort"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// States of a scored plan.
const (
	// StatePending: not filled and not expired yet.
	StatePending = "pending"
	// StateNotTriggered: expired, or voided before the fill, without a position.
	StateNotTriggered = "not_triggered"
	// StateOpen: filled, neither stopped nor finished, not expired.
	StateOpen = "open"
	// StateStopped: the position left at its stop (a stop moved to the entry
	// after the first half counts, its R is then the first half's alone).
	StateStopped = "stopped"
	// StateTargetHit: the position left at its last target.
	StateTargetHit = "target_hit"
	// StateExpiredOpen: expired in position, marked to the last close.
	StateExpiredOpen = "expired_open"
	// StateAmbiguous: one bar reached the stop and a target; the order inside
	// the bar is unknown. No R.
	StateAmbiguous = "ambiguous"
	// StateUnknown: a bar needed before the outcome was decided is missing.
	StateUnknown = "unknown"
)

// Closed reasons. Every result carries exactly one.
const (
	ReasonWaitingForEntry    = "waiting_for_entry"
	ReasonPositionOpen       = "position_open"
	ReasonExpiredNoEntry     = "expired_without_entry"
	ReasonStopBeforeEntry    = "stop_before_entry"
	ReasonEntryBeyondTarget  = "close_beyond_first_target"
	ReasonNoBarInWindow      = "no_bar_in_window"
	ReasonStopHit            = "stop_hit"
	ReasonStopToEntry        = "stop_at_entry_after_first_target"
	ReasonLastTargetHit      = "last_target_hit"
	ReasonMarkToClose        = "expired_mark_to_close"
	ReasonSameBarStopTarget  = "same_bar_stop_and_target"
	ReasonTargetBarNotStored = predictionscore.ReasonTargetBarNotStored
	ReasonBarMissing         = predictionscore.ReasonBarMissing
	ReasonCoverageUnknown    = predictionscore.ReasonCoverageUnknown
	ReasonSourceError        = predictionscore.ReasonSourceError
	ReasonNotConfigured      = predictionscore.ReasonNotConfigured
)

// Reasons lists every Reason constant, so a page can prove it words each one.
var Reasons = []string{
	ReasonWaitingForEntry, ReasonPositionOpen, ReasonExpiredNoEntry, ReasonStopBeforeEntry,
	ReasonEntryBeyondTarget, ReasonNoBarInWindow, ReasonStopHit, ReasonStopToEntry, ReasonLastTargetHit,
	ReasonMarkToClose, ReasonSameBarStopTarget, ReasonBarMissing, ReasonCoverageUnknown,
	ReasonSourceError, ReasonNotConfigured, ReasonTargetBarNotStored,
}

// Result is the outcome of replaying one plan. Prices are exact decimals as
// the caller's bars gave them or as the plan stated them; R has four decimals.
type Result struct {
	State  string
	Reason string
	// Entered is true once the position was filled, whatever happened next;
	// an unknown or ambiguous plan can have entered.
	Entered      bool
	EntryPrice   string
	EntryBarOpen *time.Time
	// TargetsHit is how many targets the bars reached, in order.
	TargetsHit  int
	ExitPrice   string
	ExitBarOpen *time.Time
	// R is set for stopped, target_hit and expired_open only.
	R *big.Rat
	// Levels and FilledWeight are set for a plan with a ladder only: each level
	// with whether and when it filled, and the weight that filled (0 to 1).
	// EntryPrice is then the average of the filled levels.
	Levels       []LevelFill
	FilledWeight *big.Rat
}

// LevelFill is one ladder level and what became of it.
type LevelFill struct {
	Price   string
	Weight  string
	Filled  bool
	BarOpen *time.Time
}

// ladderLevel is a level in the long frame while a plan is replayed.
type ladderLevel struct {
	price, weight    *big.Rat
	text, weightText string
	filled           bool
	open             time.Time
}

const MaxStockSessions = 260

// StockSessions returns market dates at midnight UTC. The regular session
// must fit the plan, but replay waits for the stored daily bar's end.
// Include one extra session so the caller can reject an oversized plan.
func StockSessions(market string, published, expires time.Time) []time.Time {
	var dates []time.Time
	end := chartseries.DailyEndAfter(market, published)
	for !end.IsZero() && len(dates) <= MaxStockSessions {
		_, closeAt, _ := chartseries.StockDay(market, end)
		if closeAt.After(expires) {
			break
		}
		if !chartseries.StockOpen(market, end).Before(published) {
			dates = append(dates, time.Unix(chartseries.EquityChartDate(market, end), 0).UTC())
		}
		end = chartseries.DailyEndAfter(market, end)
	}
	return dates
}

// Opens returns closed replay keys: UTC grid opens for crypto and UTC
// midnight market dates for whole regular stock sessions.
func Opens(p predictions.PlanRow, now time.Time) []time.Time {
	window, _ := replayWindow(p, now)
	return window
}

// replayWindow also reports whether a qualifying session is still awaiting
// its daily end (which can be later than the plan's expiry).
func replayWindow(p predictions.PlanRow, now time.Time) ([]time.Time, bool) {
	if predictions.IsQuizStock(p.Symbol) {
		sym, err := predictionscore.ParsePredictionSymbol(p.Symbol)
		if err != nil || p.TF != "1d" {
			return nil, false
		}
		market, _ := chartseries.StockRoute(sym.Exchange)
		dates := StockSessions(market, p.PublishedAt, p.ExpiresAt)
		for i, day := range dates {
			_, _, end := chartseries.StockDay(market, day)
			if end.After(now) {
				return dates[:i], true
			}
		}
		return dates, false
	}
	step, ok := predictions.Timeframes[p.TF]
	if !ok {
		return nil, false
	}
	end := p.ExpiresAt
	if now.Before(end) {
		end = now
	}
	first := predictions.FirstBarOpen(p.PublishedAt, step)
	var out []time.Time
	for o := first; !o.Add(step).After(end) && len(out) < predictions.MaxPlanBars; o = o.Add(step) {
		out = append(out, o)
	}
	return out, false
}

// rat parses a decimal; ok is false for anything else.
func rat(s string) (*big.Rat, bool) { return new(big.Rat).SetString(s) }

// Evaluate replays plan p over found, the lookups of Opens(p, now), at now.
func Evaluate(p predictions.PlanRow, found map[time.Time]predictionscore.Lookup, now time.Time) Result {
	var levels []*ladderLevel
	res := evaluate(p, found, now, &levels)
	if len(levels) > 0 {
		res.FilledWeight = new(big.Rat)
		for _, l := range levels {
			lf := LevelFill{Price: l.text, Weight: l.weightText, Filled: l.filled}
			if l.filled {
				res.FilledWeight.Add(res.FilledWeight, l.weight)
				o := l.open
				lf.BarOpen = &o
			}
			res.Levels = append(res.Levels, lf)
		}
	}
	return res
}

func evaluate(p predictions.PlanRow, found map[time.Time]predictionscore.Lookup, now time.Time, ladder *[]*ladderLevel) Result {
	sign := int64(1)
	if p.Side == predictions.SideShort {
		sign = -1
	}
	var bad bool
	neg := func(s string) *big.Rat {
		r, ok := rat(s)
		if !ok {
			bad = true
			return new(big.Rat)
		}
		if sign < 0 {
			r.Neg(r)
		}
		return r
	}
	// In the long frame a short's prices are negated, so its zone is
	// [-entry_high, -entry_low] and "higher" means more favourable.
	zoneLow, zoneHigh := neg(p.EntryLow), neg(p.EntryHigh)
	if sign < 0 {
		zoneLow, zoneHigh = zoneHigh, zoneLow
	}
	stop0 := neg(p.Stop)
	targets := make([]*big.Rat, len(p.Targets))
	for i, t := range p.Targets {
		targets[i] = neg(t)
	}
	// The ladder in the long frame, best (highest) price first: the order price
	// trades through the levels on its way down.
	var lv []*ladderLevel
	for _, l := range p.Ladder {
		w, ok := rat(l.Weight)
		if !ok {
			bad = true
			break
		}
		lv = append(lv, &ladderLevel{price: neg(l.Price), weight: w, text: l.Price, weightText: l.Weight})
	}
	if len(lv) > 0 && p.EntryRule != predictions.RuleTouch {
		bad = true // a ladder is limit orders; the store refuses the combination
	}
	sort.SliceStable(lv, func(i, j int) bool { return lv[i].price.Cmp(lv[j].price) > 0 })
	if bad || len(targets) == 0 || zoneHigh.Cmp(stop0) <= 0 {
		return Result{State: StateUnknown, Reason: ReasonCoverageUnknown}
	}
	*ladder = lv
	entry := zoneHigh
	risk := new(big.Rat).Sub(entry, stop0)
	half := p.Partial == predictions.PartialHalf
	last := len(targets) - 1

	res := Result{}
	entryText := func() string { // the plan's own text of the entry edge; close_back replaces it at the fill
		if p.Side == predictions.SideShort {
			return p.EntryLow
		}
		return p.EntryHigh
	}()
	// entry and risk start at the zone edge, which is where touch fills; close_back
	// moves them to the confirming close when it fills.
	curStop := stop0
	var firstLeg *big.Rat // R realised by the first half, once it left
	var lastClose *big.Rat
	touched := false

	// fillLevels fills every unfilled level the bar trades through (low L in the
	// long frame) that the stop in force would not reach first, and moves the
	// entry to the weight-averaged price of the filled levels.
	fillLevels := func(open time.Time, L *big.Rat) bool {
		any := false
		for _, l := range lv {
			if !l.filled && l.price.Cmp(curStop) > 0 && L.Cmp(l.price) <= 0 {
				l.filled, l.open, any = true, open, true
			}
		}
		if !any {
			return false
		}
		sumW, sumWP := new(big.Rat), new(big.Rat)
		for _, l := range lv {
			if l.filled {
				sumW.Add(sumW, l.weight)
				sumWP.Add(sumWP, new(big.Rat).Mul(l.weight, l.price))
			}
		}
		entry = new(big.Rat).Quo(sumWP, sumW)
		risk = new(big.Rat).Sub(entry, stop0)
		shown := new(big.Rat).Set(entry)
		if sign < 0 {
			shown.Neg(shown)
		}
		entryText = shown.FloatString(8)
		res.EntryPrice = entryText
		return true
	}

	r := func(exit *big.Rat) *big.Rat { // R of a full exit at exit
		return new(big.Rat).Quo(new(big.Rat).Sub(exit, entry), risk)
	}
	// finalR is R of leaving the rest of the position at exit.
	finalR := func(exit *big.Rat) *big.Rat {
		if firstLeg == nil {
			return r(exit)
		}
		rest := r(exit)
		rest.Mul(rest, big.NewRat(1, 2))
		return rest.Add(rest, firstLeg)
	}
	exitText := func(exit *big.Rat) string {
		v := new(big.Rat).Set(exit)
		if sign < 0 {
			v.Neg(v)
		}
		return v.FloatString(8)
	}
	unknown := func(reason string) Result {
		res.State, res.Reason = StateUnknown, reason
		return res
	}
	filled := func(open time.Time) {
		res.Entered, res.EntryPrice = true, entryText
		o := open
		res.EntryBarOpen = &o
	}
	finish := func(state, reason string, open time.Time, exit, rr *big.Rat) Result {
		res.State, res.Reason, res.R = state, reason, rr
		res.ExitPrice = exitText(exit)
		o := open
		res.ExitBarOpen = &o
		return res
	}

	window, waiting := replayWindow(p, now)
	for _, open := range window {
		lookup, ok := found[open]
		switch {
		case !ok || lookup.Err == predictionscore.ErrBarMissing:
			if predictions.IsQuizStock(p.Symbol) {
				sym, _ := predictionscore.ParsePredictionSymbol(p.Symbol)
				market, _ := chartseries.StockRoute(sym.Exchange)
				_, _, end := chartseries.StockDay(market, open)
				if now.Before(end.Add(24 * time.Hour)) {
					res.State, res.Reason = StatePending, ReasonTargetBarNotStored
					if res.Entered {
						res.State = StateOpen
					}
					return res
				}
			}
			return unknown(ReasonBarMissing)
		case lookup.Err == predictionscore.ErrCoverageUnknown:
			return unknown(ReasonCoverageUnknown)
		case lookup.Err == predictionscore.ErrNotConfigured:
			return unknown(ReasonNotConfigured)
		case lookup.Err != nil:
			return unknown(ReasonSourceError)
		}
		bar := lookup.Bar
		hi, ok1 := rat(bar.High)
		lo, ok2 := rat(bar.Low)
		cl, ok3 := rat(bar.Close)
		if !ok1 || !ok2 || !ok3 || bar.Partial {
			return unknown(ReasonCoverageUnknown)
		}
		// The bar in the long frame.
		H, L, C := hi, lo, cl
		if sign < 0 {
			H, L, C = new(big.Rat).Neg(lo), new(big.Rat).Neg(hi), new(big.Rat).Neg(cl)
		}
		lastClose = C
		overlap := L.Cmp(zoneHigh) <= 0 && H.Cmp(zoneLow) >= 0
		stopHit := L.Cmp(curStop) <= 0

		if !res.Entered {
			switch p.EntryRule {
			case predictions.RuleTouch:
				if len(lv) > 0 {
					// the first fill needs the best level reached and the zone overlapped
					if L.Cmp(lv[0].price) > 0 || H.Cmp(zoneLow) < 0 {
						continue
					}
					fillLevels(open, L)
				} else if !overlap {
					continue
				}
				filled(open)
				anyTarget := H.Cmp(targets[0]) >= 0
				switch {
				case stopHit && anyTarget:
					res.State, res.Reason = StateAmbiguous, ReasonSameBarStopTarget
					return res
				case stopHit:
					return finish(StateStopped, ReasonStopHit, open, curStop, r(curStop))
				}
				continue // a target alone cannot be placed after the fill
			default: // close_back
				if (touched || overlap) && stopHit {
					return Result{State: StateNotTriggered, Reason: ReasonStopBeforeEntry}
				}
				touched = touched || overlap
				if touched && C.Cmp(zoneHigh) > 0 {
					if C.Cmp(targets[0]) >= 0 {
						// the move to the first target already happened: no trade left to take
						return Result{State: StateNotTriggered, Reason: ReasonEntryBeyondTarget}
					}
					entry, entryText = C, bar.Close
					risk = new(big.Rat).Sub(entry, stop0)
					filled(open)
				}
				continue
			}
		}

		// A bar that fills a deeper level is a fill bar too: it decides only a
		// stop or an ambiguity, a target in it is not credited.
		if len(lv) > 0 && fillLevels(open, L) {
			next := res.TargetsHit
			anyTarget := next <= last && H.Cmp(targets[next]) >= 0
			switch {
			case stopHit && anyTarget:
				res.State, res.Reason = StateAmbiguous, ReasonSameBarStopTarget
				return res
			case stopHit:
				reason := ReasonStopHit
				if firstLeg != nil {
					reason = ReasonStopToEntry
				}
				return finish(StateStopped, reason, open, curStop, finalR(curStop))
			}
			continue
		}

		// In position: the stop in force is the one set before this bar.
		hit := 0
		for j := res.TargetsHit; j <= last && H.Cmp(targets[j]) >= 0; j++ {
			hit++
		}
		if stopHit && hit > 0 {
			res.State, res.Reason = StateAmbiguous, ReasonSameBarStopTarget
			return res
		}
		if stopHit {
			reason := ReasonStopHit
			if firstLeg != nil {
				reason = ReasonStopToEntry
			}
			return finish(StateStopped, reason, open, curStop, finalR(curStop))
		}
		if hit > 0 {
			if half && res.TargetsHit == 0 {
				firstLeg = r(targets[0])
				firstLeg.Mul(firstLeg, big.NewRat(1, 2))
			}
			res.TargetsHit += hit
			if res.TargetsHit == len(targets) && (!half || last > 0) {
				return finish(StateTargetHit, ReasonLastTargetHit, open, targets[last], finalR(targets[last]))
			}
			if firstLeg != nil {
				curStop = entry // takes effect from the next bar
			}
		}
	}

	if !now.Before(p.ExpiresAt) && !waiting {
		if len(window) == 0 {
			// no whole bar fits between publication and expiry: nothing was examined
			return Result{State: StateUnknown, Reason: ReasonNoBarInWindow}
		}
		if !res.Entered {
			return Result{State: StateNotTriggered, Reason: ReasonExpiredNoEntry}
		}
		res.State, res.Reason = StateExpiredOpen, ReasonMarkToClose
		res.R = finalR(lastClose)
		res.ExitPrice = exitText(lastClose)
		o := window[len(window)-1]
		res.ExitBarOpen = &o
		return res
	}
	if res.Entered {
		res.State, res.Reason = StateOpen, ReasonPositionOpen
		return res
	}
	res.State, res.Reason = StatePending, ReasonWaitingForEntry
	return res
}
