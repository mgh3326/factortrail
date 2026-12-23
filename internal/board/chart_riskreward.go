package board

import (
	"crypto/sha256"
	"fmt"
	"math/big"
	"net/http"
	"strings"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/riskreward"
)

type rrLevels struct{ Side, Entry, Stop, Target, Target2, Low, High string }

// rrPrefill is a chart link's displayed levels beside the exact rationals of
// the values whose decimal expansion does not end.
type rrPrefill struct {
	Side, Entry, Stop, Target, Target2               string
	EntryExact, StopExact, TargetExact, Target2Exact string
}

type rrChartView struct {
	Preference string
	Pattern    rrLevels
	Prefill    *rrPrefill
	Plans      []planOption
	// Stat names the stored statistic of the pattern the preview shows; nil
	// unless the store is enabled and keeps that kind (hk 9123).
	Stat *chartPatternStat
}

func (s server) prepareRiskReward(r *http.Request, v *chartView) {
	if _, _, ok := riskreward.MarketTerms(v.Market); !ok {
		return
	}
	rr := &rrChartView{}
	if id, ok := auth.IdentityFrom(r.Context()); ok && id.Email != "" {
		rr.Preference = fmt.Sprintf("%x", sha256.Sum256([]byte(auth.PrincipalKey(id.Email))))
	}
	var patternKind, patternSide string
	if v.Practice != nil && v.Practice.CupPreview != nil {
		p := v.Practice.CupPreview
		rr.Pattern = rrLevels{Side: "long", Entry: p.Neckline, Stop: p.Stop, Target: p.MinTarget, Target2: p.MaxTarget}
		patternKind, patternSide = chartseries.PatternCup, "long"
	} else if v.Data != nil {
		for i := len(v.Data.Patterns) - 1; i >= 0; i-- {
			p := v.Data.Patterns[i].rr
			if p.Entry == "" {
				continue
			}
			targets := []string{p.Target}
			if p.Target2 != "" {
				targets = append(targets, p.Target2)
			}
			if _, reason := riskreward.Calculate(riskreward.Input{
				Market: v.Market, Side: p.Side, Entry: p.Entry, Stop: p.Stop, Targets: targets,
			}); reason == "" {
				rr.Pattern = p
				patternKind, patternSide = v.Data.Patterns[i].Kind, p.Side
				break
			}
		}
	}
	if stored, direction := storedPatternKey(patternKind, patternSide); stored != "" && s.patternStore != nil {
		rr.Stat = &chartPatternStat{Symbol: v.Symbol, TF: v.TF, Kind: stored, Direction: direction}
	}
	if q := r.URL.Query(); v.Practice == nil && q.Has("rr_side") {
		values := rrPrefill{Side: q.Get("rr_side"), Entry: q.Get("rr_entry"), Stop: q.Get("rr_stop"),
			Target: q.Get("rr_target"), Target2: q.Get("rr_target2")}
		exact := func(name string) string {
			text := strings.TrimSpace(q.Get(name))
			if _, ok := parseRRExact(text); ok {
				return text
			}
			return ""
		}
		values.EntryExact, values.StopExact = exact("rr_entry_exact"), exact("rr_stop_exact")
		values.TargetExact, values.Target2Exact = exact("rr_target_exact"), exact("rr_target2_exact")
		if (values.Side == "long" || values.Side == "short") && len(values.Entry) <= 80 &&
			len(values.Stop) <= 80 && len(values.Target) <= 80 && len(values.Target2) <= 80 {
			rr.Prefill = &values
		}
	}
	v.RiskReward = rr
	if v.Practice == nil && s.plans != nil {
		if sym := positionSymbol(v.Market, v.Symbol); sym != "" {
			if v.plansRead {
				rr.Plans = v.plans
			} else {
				rr.Plans = s.planOptions(r.Context(), sym, lineCurrency(sym))
			}
			if v.PosOn {
				for _, plan := range rr.Plans {
					if plan.Position {
						v.PosPlans = append(v.PosPlans, plan)
					}
				}
			}
		}
	}
}

type rrPreview struct {
	Entry, Stop, Quantity, Loss, Budget, Basis, Reason string
	PercentValid                                       bool
	Rows                                               []rrPreviewRow
	// planned is the priced trade the stored expected value is computed from.
	planned *rrPlanned
	// StatEV is the expected value under the stored statistic, StatSample its
	// sample; StatErr says why the statistic could not be read.
	StatEV, StatErr, StatTitle string
	StatSample                 int64
}

// rrPlanned is the trade a preview priced: entry, stop, and the ratio to the
// first target.
type rrPlanned struct{ entry, stop, ratio *big.Rat }

type rrPreviewRow struct {
	Number                                          int
	Price, Risk, Reward, Ratio, NetRatio, BreakEven string
}

var rrReasonText = map[riskreward.Reason]string{
	riskreward.InvalidMarket:   "지원하는 시장을 고르세요.",
	riskreward.InvalidSide:     "매수 또는 매도를 고르세요.",
	riskreward.InvalidEntry:    "진입가는 0보다 큰 소수로 입력하세요.",
	riskreward.InvalidStop:     "손절가는 0보다 큰 소수로 입력하세요.",
	riskreward.ZeroRisk:        "진입가와 손절가는 달라야 합니다.",
	riskreward.WrongStopSide:   "손절가는 매수 진입가 아래, 매도 진입가 위에 있어야 합니다.",
	riskreward.InvalidTargets:  "목표가를 한 개 또는 두 개 입력하세요.",
	riskreward.InvalidTarget:   "목표가는 0보다 큰 소수로 입력하세요.",
	riskreward.WrongTargetSide: "목표가는 매수 진입가 위, 매도 진입가 아래에 있어야 합니다.",
	riskreward.InvalidAccount:  "계좌 금액은 0보다 큰 소수로 입력하세요.",
	riskreward.InvalidPercent:  "위험 비율은 0% 초과 100% 이하로 입력하세요.",
}

func (s server) chartRiskReward(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, maxPositionForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	if form(r, "kind") == predictions.PracticeTopDown {
		rows := topDownRiskPreview(form(r, "market"), form(r, "td_direction"), form(r, "td_entry"),
			form(r, "td_stop"), form(r, "td_target"), form(r, "td_target2"))
		s.render(w, r, "chart-top-down-risk", rows, http.StatusOK)
		return
	}
	view := riskRewardPreview(r)
	s.attachPlannedPatternEV(r, &view)
	s.render(w, r, "rr-preview", view, http.StatusOK)
}

func riskRewardPreview(r *http.Request) rrPreview {
	in := riskreward.Input{
		Market: form(r, "market"), Side: form(r, "side"), Entry: form(r, "rr_entry"), Stop: form(r, "stop"),
		Account: form(r, "rr_account"), RiskPercent: form(r, "rr_percent"),
	}
	targets := [2]string{form(r, "target"), form(r, "target2")}
	view := rrPreview{PercentValid: riskreward.ValidPercent(in.RiskPercent)}
	if form(r, "rr_position") == "1" {
		if in.Side != "long" && in.Side != "short" {
			view.Reason = rrReasonText[riskreward.InvalidSide]
			return view
		}
		if _, ok := riskreward.PositiveDecimal(in.Stop); !ok {
			view.Reason = rrReasonText[riskreward.InvalidStop]
			return view
		}
		switch form(r, "entry") {
		case predictions.EntryLimit:
			ladder, reason := ladderOf(r)
			if reason != "" {
				view.Reason = reason
				return view
			}
			lo, hi := ladderRange(ladder)
			if stop := in.Stop; stop != "" && !beyond(stop, lo, hi, in.Side == "long", true) {
				view.Reason = "손절가는 모든 지정가 진입 수준의 바깥에 있어야 합니다."
				return view
			}
			in.Entry = exactDecimal(adverseEntry(lo, hi, in.Side))
			if len(ladder) > 1 {
				view.Basis = "추정 진입가 · 사다리 중 가장 불리한 가격"
			}
		case "plan":
			lo, lowOK := riskreward.PositiveDecimal(form(r, "rr_low"))
			hi, highOK := riskreward.PositiveDecimal(form(r, "rr_high"))
			if lowOK && highOK && in.Stop != "" && !beyond(in.Stop, lo, hi, in.Side == "long", true) {
				view.Reason = "손절가는 모든 계획 진입 수준의 바깥에 있어야 합니다."
				return view
			}
			view.Basis = "추정 진입가 · 계획 진입 수준 중 가장 불리한 가격"
		case predictions.EntryMarket:
			view.Basis = "추정 진입가 · 마지막 표시 가격 기준"
		}
	}
	prices := riskreward.Prices{}
	if rat, reason := rrLinkExactNamed(form(r, "rr_entry_exact"), in.Entry, riskreward.InvalidEntry); reason != "" {
		view.Reason = rrReasonText[reason]
		return view
	} else if rat != nil {
		prices.Entry = rat
	}
	if rat, reason := rrLinkExactNamed(form(r, "rr_stop_exact"), in.Stop, riskreward.InvalidStop); reason != "" {
		view.Reason = rrReasonText[reason]
		return view
	} else if rat != nil {
		prices.Stop = rat
	}
	targetExacts := [2]string{form(r, "rr_target_exact"), form(r, "rr_target2_exact")}
	var exactTargets []*big.Rat
	exactTargetsSet := false
	for i, target := range targets {
		if target == "" {
			continue
		}
		in.Targets = append(in.Targets, target)
		rat, reason := rrLinkExactNamed(targetExacts[i], target, riskreward.InvalidTarget)
		if reason != "" {
			view.Reason = rrReasonText[reason]
			return view
		}
		if rat != nil {
			exactTargetsSet = true
		}
		exactTargets = append(exactTargets, rat)
	}
	if exactTargetsSet {
		prices.Targets = make([]*big.Rat, len(exactTargets))
		for i, rat := range exactTargets {
			if rat != nil {
				prices.Targets[i] = rat
				continue
			}
			typed, _ := riskreward.PositiveDecimal(in.Targets[i])
			prices.Targets[i] = typed
		}
	}
	out, reason := riskreward.CalculatePrices(in, prices)
	if reason != "" {
		view.Reason = rrReasonText[reason]
		return view
	}
	view.Entry, view.Stop = in.Entry, in.Stop
	if out.Quantity != nil {
		view.Quantity, view.Loss, view.Budget = exactDecimal(out.Quantity), exactDecimal(out.Loss), exactDecimal(out.Budget)
	}
	// out.Targets[0] is the first target only when it was entered; with a blank
	// first target it holds the second target's result.
	if len(out.Targets) > 0 && targets[0] != "" {
		entry := prices.Entry
		if entry == nil {
			entry, _ = riskreward.PositiveDecimal(in.Entry)
		}
		stop := prices.Stop
		if stop == nil {
			stop, _ = riskreward.PositiveDecimal(in.Stop)
		}
		view.planned = &rrPlanned{entry: entry, stop: stop, ratio: out.Targets[0].Ratio}
	}
	resultIndex := 0
	for i, target := range targets {
		if target == "" {
			continue
		}
		result := out.Targets[resultIndex]
		view.Rows = append(view.Rows, rrPreviewRow{
			Number: i + 1, Price: target, Risk: exactDecimal(out.Risk), Reward: exactDecimal(result.Reward),
			Ratio: rrRounded(result.Ratio), NetRatio: rrRounded(result.NetRatio),
			BreakEven: rrRounded(new(big.Rat).Mul(result.BreakEven, big.NewRat(100, 1))) + "%",
		})
		resultIndex++
	}
	return view
}

// parseRRExact reads a link's exact rational: a positive decimal, or n/d with
// each side at most 40 digits. A typed price field never accepts n/d.
func parseRRExact(text string) (*big.Rat, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, false
	}
	if num, den, has := strings.Cut(text, "/"); has {
		if strings.Contains(den, "/") || len(num) == 0 || len(den) == 0 ||
			len(num) > 40 || len(den) > 40 ||
			strings.Trim(num, "0123456789") != "" || strings.Trim(den, "0123456789") != "" {
			return nil, false
		}
		n, okNum := new(big.Int).SetString(num, 10)
		d, okDen := new(big.Int).SetString(den, 10)
		if !okNum || !okDen || d.Sign() == 0 {
			return nil, false
		}
		rat := new(big.Rat).SetFrac(n, d)
		return rat, rat.Sign() > 0
	}
	if len(text) > 80 {
		return nil, false
	}
	rat, ok := riskreward.PositiveDecimal(text)
	return rat, ok && rat.Sign() > 0
}

// rrLinkExactNamed applies a link's exact value only while the form field
// still equals its shown text. A malformed exact value is refused, not ignored.
func rrLinkExactNamed(exactText, shown string, invalid riskreward.Reason) (*big.Rat, riskreward.Reason) {
	if exactText == "" {
		return nil, ""
	}
	rat, ok := parseRRExact(exactText)
	if !ok {
		return nil, invalid
	}
	if shown != exactDecimal(rat) {
		return nil, ""
	}
	return rat, ""
}

func adverseEntry(lo, hi *big.Rat, side string) *big.Rat {
	if side == "short" {
		return lo
	}
	return hi
}

func rrRounded(r *big.Rat) string {
	s := strings.TrimRight(strings.TrimRight(r.FloatString(6), "0"), ".")
	if s == "-0" {
		return "0"
	}
	return s
}
