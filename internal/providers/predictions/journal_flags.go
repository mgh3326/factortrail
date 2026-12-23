package predictions

import (
	"cmp"
	"math/big"
	"slices"
)

type TradeJournalFlagKey string

const (
	JournalChase        TradeJournalFlagKey = "chase"
	JournalLateStop     TradeJournalFlagKey = "late_stop"
	JournalOversize     TradeJournalFlagKey = "oversize"
	JournalUnplannedAdd TradeJournalFlagKey = "unplanned_add"
)

type TradeJournalFlagState string

const (
	JournalFlagRaised  TradeJournalFlagState = "raised"
	JournalFlagClear   TradeJournalFlagState = "clear"
	JournalFlagUnknown TradeJournalFlagState = "unknown"
)

type TradeJournalFlag struct {
	Key     TradeJournalFlagKey   `json:"key"`
	State   TradeJournalFlagState `json:"state"`
	Reason  string                `json:"reason,omitempty"`
	Numbers map[string]string     `json:"numbers,omitempty"`
}

func (f *TradeJournalFlag) decide(raised bool) {
	f.State, f.Reason = JournalFlagClear, ""
	if raised {
		f.State = JournalFlagRaised
	}
}

func (f *TradeJournalFlag) number(key string, value *big.Rat) {
	if value != nil {
		places, _ := value.FloatPrec()
		f.Numbers[key] = value.FloatString(places)
	}
}

func journalFlagNumber(text string) *big.Rat {
	r, ok := tradeJournalUnsigned(text)
	if !ok || r.Sign() <= 0 {
		return nil
	}
	return r
}

// EvaluateTradeJournalFlags compares the journal fields to the timely plan.
// All comparisons use exact arithmetic and are independent of trade outcome.
func EvaluateTradeJournalFlags(e TradeJournalEntry) []TradeJournalFlag {
	flags := []TradeJournalFlag{{Key: JournalChase}, {Key: JournalLateStop}, {Key: JournalOversize}, {Key: JournalUnplannedAdd}}
	p := e.Plan
	reason := ""
	switch {
	case p == nil:
		reason = "no_plan"
	case p.RecordedAt.IsZero() || e.PlanCutoff().IsZero():
		reason = "missing_fields"
	case e.PlanRecordedLate():
		reason = "late_plan"
	}
	if reason != "" {
		for i := range flags {
			flags[i].State, flags[i].Reason = JournalFlagUnknown, reason
		}
		return flags
	}
	for i := range flags {
		flags[i].State, flags[i].Reason = JournalFlagUnknown, "missing_fields"
		flags[i].Numbers = make(map[string]string)
	}
	chase, lateStop, oversize, add := &flags[0], &flags[1], &flags[2], &flags[3]
	sideMismatch := p.Side != e.Side
	entry, exit, stop := journalFlagNumber(e.EntryPrice), journalFlagNumber(e.ExitPrice), journalFlagNumber(e.InitialStop)
	qty, planQty, planStop := journalFlagNumber(e.Quantity), journalFlagNumber(p.Quantity), journalFlagNumber(p.InitialStop)
	reference := p.ReferenceEntryPrice()
	var tolerance, qtyLimit *big.Rat
	if reference != nil && reference.Sign() > 0 {
		tolerance = new(big.Rat).Quo(reference, big.NewRat(1000, 1))
	} else {
		reference = nil
	}
	if planQty != nil {
		qtyLimit = new(big.Rat).Mul(planQty, big.NewRat(105, 100))
	}
	directional := e.Side == "long" || e.Side == "short"
	// Convert price movement to the trade's direction before comparing it.
	beyond := func(from, to *big.Rat) bool {
		if e.Side == "short" {
			from, to = to, from
		}
		return new(big.Rat).Sub(to, from).Cmp(tolerance) > 0
	}

	edge := reference
	for i, level := range p.EntryLevels {
		price := journalFlagNumber(level.Price)
		if price == nil {
			edge = nil
			break
		}
		if i == 0 || (e.Side == "long" && price.Cmp(edge) > 0) || (e.Side == "short" && price.Cmp(edge) < 0) {
			edge = price
		}
	}
	chase.number("entry_price", entry)
	chase.number("planned_entry_edge", edge)
	chase.number("price_tolerance", tolerance)
	if sideMismatch {
		chase.State, chase.Reason = JournalFlagUnknown, "side_mismatch"
	} else if directional && entry != nil && edge != nil && tolerance != nil {
		chase.decide(beyond(edge, entry))
	}

	lateStop.number("exit_price", exit)
	lateStop.number("planned_stop", planStop)
	lateStop.number("price_tolerance", tolerance)
	if sideMismatch {
		lateStop.State, lateStop.Reason = JournalFlagUnknown, "side_mismatch"
	} else if e.ClosedAt == nil {
		lateStop.Reason = "open_trade"
	} else if directional && exit != nil && planStop != nil && tolerance != nil {
		lateStop.decide(beyond(exit, planStop))
	}

	add.number("quantity", qty)
	add.number("quantity_limit", qtyLimit)
	add.number("entry_price", entry)
	add.number("planned_reference", reference)
	add.number("price_tolerance", tolerance)
	if sideMismatch {
		add.State, add.Reason = JournalFlagUnknown, "side_mismatch"
	} else if directional && qty != nil && qtyLimit != nil && entry != nil && reference != nil {
		add.decide(qty.Cmp(qtyLimit) > 0 && beyond(entry, reference))
	}

	riskPct, riskLimit := journalFlagNumber(p.RiskPct), big.NewRat(5, 1)
	oversize.number("planned_risk_pct", riskPct)
	oversize.number("risk_pct_limit", riskLimit)
	actualLoss, planLoss := journalFlagLoss(qty, entry, stop), journalFlagLoss(planQty, reference, planStop)
	oversize.number("actual_loss", actualLoss)
	if planLoss != nil {
		lossLimit := new(big.Rat).Mul(planLoss, big.NewRat(105, 100))
		oversize.number("loss_limit", lossLimit)
		if actualLoss != nil {
			comparedLoss := actualLoss
			if add.State == JournalFlagRaised {
				comparedLoss = journalFlagLoss(planQty, entry, stop)
				oversize.number("loss_at_planned_quantity", comparedLoss)
			}
			oversize.decide(comparedLoss.Cmp(lossLimit) > 0)
			if oversize.State == JournalFlagClear && actualLoss.Cmp(lossLimit) > 0 {
				oversize.Reason = "covered_by_unplanned_add"
			}
		}
	}
	if riskPct != nil && riskPct.Cmp(riskLimit) > 0 {
		oversize.decide(true)
	}
	return flags
}

func journalFlagLoss(qty, entry, stop *big.Rat) *big.Rat {
	if qty == nil || entry == nil || stop == nil {
		return nil
	}
	distance := new(big.Rat).Sub(entry, stop)
	return distance.Mul(qty, distance.Abs(distance))
}

// TradeJournalPauseFlags reports rules raised on both of the two latest
// evaluated closed trades. An entirely unknown trade does not count.
func TradeJournalPauseFlags(entries []TradeJournalEntry) []TradeJournalFlagKey {
	var closed []TradeJournalEntry
	for _, e := range entries {
		if !e.Deleted && e.ClosedAt != nil {
			closed = append(closed, e)
		}
	}
	slices.SortFunc(closed, func(a, b TradeJournalEntry) int {
		if order := b.ClosedAt.Compare(*a.ClosedAt); order != 0 {
			return order
		}
		return cmp.Compare(b.EntryID, a.EntryID)
	})
	var latest []TradeJournalFlag
	for _, e := range closed {
		flags := EvaluateTradeJournalFlags(e)
		if !slices.ContainsFunc(flags, func(f TradeJournalFlag) bool { return f.State != JournalFlagUnknown }) {
			continue
		}
		if latest == nil {
			latest = flags
			continue
		}
		var pause []TradeJournalFlagKey
		for i, f := range flags {
			if f.State == JournalFlagRaised && latest[i].State == JournalFlagRaised {
				pause = append(pause, f.Key)
			}
		}
		return pause
	}
	return nil
}
