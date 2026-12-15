package board

import (
	"math/big"
	"net/http"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

// Expected value of the user's planned trade on the chart (hk 9123). The chart
// preview takes the stored statistic of the pattern it is showing and asks
// what the user's own entry, stop and first target are worth under it.

// chartPatternStat names the stored statistic a chart preview may use.
type chartPatternStat struct {
	Symbol, TF, Kind, Direction string
}

// patternStatDirection is the stored direction of a trade side.
var patternStatDirection = map[string]string{"long": "up", "short": "down"}

// storedPatternKey maps a chart pattern kind and trade side to the stored kind
// and direction. Flags and pennants are stored per direction; a kind the store
// does not keep yields no key.
func storedPatternKey(kind, side string) (string, string) {
	direction, ok := patternStatDirection[side]
	if !ok {
		return "", ""
	}
	stored := kind
	switch kind {
	case chartseries.PatternFlag:
		stored = map[string]string{"up": "bull_flag", "down": "bear_flag"}[direction]
	case chartseries.PatternPennant:
		stored = map[string]string{"up": "bull_pennant", "down": "bear_pennant"}[direction]
	}
	if storedPatKindText[stored] == "" {
		return "", ""
	}
	return stored, direction
}

// chartPatternStatForm reads the stored-statistic fields of the preview form.
// Anything that does not name a stored kind, direction, timeframe or symbol
// disables the lookup. So does a trade side that differs from the stored
// direction: the side is editable (the 방향 select, a plan's side), while the
// statistic belongs to the pattern, so a mismatch would score the wrong trade.
func chartPatternStatForm(r *http.Request) (chartPatternStat, bool) {
	stat := chartPatternStat{
		Symbol: form(r, "symbol"), TF: form(r, "tf"),
		Kind: form(r, "stat_kind"), Direction: form(r, "stat_direction"),
	}
	market := form(r, "market")
	ok := storedPatternMarkets[market] != "" && storedPatternTFSupported(market, stat.TF) &&
		stat.Symbol != "" && len(stat.Symbol) <= 80 && storedPatKindText[stat.Kind] != "" &&
		(stat.Direction == "up" || stat.Direction == "down") &&
		patternStatDirection[form(r, "side")] == stat.Direction
	return stat, ok
}

// patternPlannedEV is the expected value in R of the planned trade under a
// stored statistic: EV = p·RR − (1−p) − cost_r. p is the target-before-stop
// rate of the stop width nearest the planned stop (a tie takes the tight one),
// RR is the planned first-target ratio, and cost_r is the stored round-trip
// cost over the planned risk distance. Missing inputs show "—"; a thin sample
// or no edge replaces the value, as on the screener.
func patternPlannedEV(evidence PatternChartEvidence, entry, stop, ratio *big.Rat) string {
	stat := evidence.Stat
	if stat == nil {
		return "—"
	}
	if entry == nil || stop == nil || ratio == nil || entry.Sign() <= 0 {
		return "—"
	}
	risk := new(big.Rat).Abs(new(big.Rat).Sub(entry, stop))
	if risk.Sign() == 0 {
		return "—"
	}
	type width struct{ stop, rate *big.Rat }
	widths := []width{
		{patternStatNumber(evidence.StopTight), patternStatNumber(stat.TargetBeforeTightStopRate)},
		{patternStatNumber(evidence.StopWide), patternStatNumber(stat.TargetBeforeWideStopRate)},
	}
	var nearest *width
	var nearestGap *big.Rat
	for i := range widths {
		if widths[i].stop == nil {
			continue
		}
		gap := new(big.Rat).Abs(new(big.Rat).Sub(stop, widths[i].stop))
		if nearest == nil || gap.Cmp(nearestGap) < 0 {
			nearest, nearestGap = &widths[i], gap
		}
	}
	cost := patternStatNumber(stat.CostBps)
	if nearest == nil || nearest.rate == nil || cost == nil {
		return "—"
	}
	p := nearest.rate
	costR := new(big.Rat).Mul(cost, entry)
	costR.Quo(costR, big.NewRat(10000, 1))
	costR.Quo(costR, risk)
	ev := new(big.Rat).Mul(p, ratio)
	ev.Sub(ev, new(big.Rat).Sub(big.NewRat(1, 1), p))
	ev.Sub(ev, costR)
	if stat.SampleCount < patternMinSample {
		return patternSampleText(stat.SampleCount)
	}
	if ev.Sign() <= 0 {
		return "우위 없음"
	}
	return patternEVText(ev)
}

// attachPlannedPatternEV adds the stored-statistic line to a preview when the
// form names a stored statistic and the store has one for it.
func (s server) attachPlannedPatternEV(r *http.Request, view *rrPreview) {
	if s.patternStore == nil || view.planned == nil || view.Reason != "" {
		return
	}
	stat, ok := chartPatternStatForm(r)
	if !ok {
		return
	}
	evidence, err := s.patternStore.ReadPatternChartEvidence(r.Context(), form(r, "market"), stat.TF, stat.Symbol, stat.Kind, stat.Direction)
	if err != nil {
		if r.Context().Err() == nil {
			view.StatErr = "저장된 기대값 통계를 읽지 못했습니다."
		}
		return
	}
	if evidence.Stat == nil {
		return
	}
	view.StatEV = patternPlannedEV(evidence, view.planned.entry, view.planned.stop, view.planned.ratio)
	view.StatSample = evidence.Stat.SampleCount
	view.StatTitle = patternStatNote
}
