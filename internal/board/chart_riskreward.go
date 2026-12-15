package board

import (
	"crypto/sha256"
	"fmt"
	"math/big"
	"net/http"
	"strings"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/riskreward"
)

type rrLevels struct{ Side, Entry, Stop, Target, Target2, Low, High string }

type rrChartView struct {
	Preference string
	Pattern    rrLevels
	Prefill    *rrLevels
	Plans      []planOption
}

func (s server) prepareRiskReward(r *http.Request, v *chartView) {
	if _, _, ok := riskreward.MarketTerms(v.Market); !ok {
		return
	}
	rr := &rrChartView{}
	if id, ok := auth.IdentityFrom(r.Context()); ok && id.Email != "" {
		rr.Preference = fmt.Sprintf("%x", sha256.Sum256([]byte(auth.PrincipalKey(id.Email))))
	}
	if v.Practice != nil && v.Practice.CupPreview != nil {
		p := v.Practice.CupPreview
		rr.Pattern = rrLevels{Side: "long", Entry: p.Neckline, Stop: p.Stop, Target: p.MinTarget, Target2: p.MaxTarget}
	} else if v.Data != nil {
		for i := len(v.Data.Patterns) - 1; i >= 0; i-- {
			if p := v.Data.Patterns[i].rr; p.Entry != "" {
				rr.Pattern = p
				break
			}
		}
	}
	if q := r.URL.Query(); v.Practice == nil && q.Has("rr_side") {
		values := rrLevels{Side: q.Get("rr_side"), Entry: q.Get("rr_entry"), Stop: q.Get("rr_stop"),
			Target: q.Get("rr_target"), Target2: q.Get("rr_target2")}
		if (values.Side == "long" || values.Side == "short") && len(values.Entry) <= 80 &&
			len(values.Stop) <= 80 && len(values.Target) <= 80 && len(values.Target2) <= 80 {
			rr.Prefill = &values
		}
	}
	v.RiskReward = rr
	if v.Practice == nil && s.plans != nil {
		if sym := positionSymbol(v.Market, v.Symbol); sym != "" {
			rr.Plans = s.planOptions(r.Context(), sym, lineCurrency(sym))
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
}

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
	s.render(w, r, "rr-preview", riskRewardPreview(r), http.StatusOK)
}

func riskRewardPreview(r *http.Request) rrPreview {
	in := riskreward.Input{
		Market: form(r, "market"), Side: form(r, "side"), Entry: form(r, "rr_entry"), Stop: form(r, "stop"),
		Account: form(r, "rr_account"), RiskPercent: form(r, "rr_percent"),
	}
	targets := [2]string{form(r, "target"), form(r, "target2")}
	view := rrPreview{PercentValid: riskreward.ValidPercent(in.RiskPercent)}
	if form(r, "rr_position") == "1" {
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
	for _, target := range targets {
		if target != "" {
			in.Targets = append(in.Targets, target)
		}
	}
	out, reason := riskreward.Calculate(in)
	if reason != "" {
		view.Reason = rrReasonText[reason]
		return view
	}
	view.Entry, view.Stop = in.Entry, in.Stop
	if out.Quantity != nil {
		view.Quantity, view.Loss, view.Budget = exactDecimal(out.Quantity), exactDecimal(out.Loss), exactDecimal(out.Budget)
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
