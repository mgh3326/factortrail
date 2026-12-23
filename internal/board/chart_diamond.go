package board

import (
	"math/big"
	"sort"
	"strings"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

var diamondVolumeText = map[string]string{
	chartseries.DiamondVolumeSequence: "거래량 확산기 많음 · 수렴기 감소 · 돌파 급증",
	chartseries.DiamondVolumeHeavy:    "거래량 확산기 많음 · 돌파 급증 없음",
	chartseries.DiamondVolumeSpike:    "거래량 수렴기 감소 없음 · 돌파 급증",
	chartseries.DiamondVolumeOther:    "거래량 수렴기 감소·돌파 급증 없음",
	chartseries.DiamondVolumeUnknown:  "거래량 미확인",
	chartseries.DiamondVolumePending:  "돌파 거래량 대기",
}

var diamondStopNames = [2]string{"반대 꼭짓점", "최근 스윙"}

func diamondExitText(exit chartseries.DiamondExit) string {
	label := map[string]string{
		chartseries.DiamondExitOpen:        "보유 중",
		chartseries.DiamondExitHalfOpen:    "절반 청산 · 잔여 보유 중",
		chartseries.DiamondExitAtEntry:     "잔여 손절",
		chartseries.DiamondExitTargetTwo:   "2차 목표 도달",
		chartseries.DiamondExitInvalidRisk: "평가 불가 (손절이 손실 방향에 없음)",
		chartseries.PatTargetReached:       "1차 목표 도달",
		chartseries.PatStopped:             "손절 도달",
		chartseries.PatAmbiguous:           "같은 봉에서 순서 불명",
	}[exit.State]
	if exit.R != nil {
		label += " · 실현 " + rrText(exit.R) + "R"
	}
	return label
}

func diamondTradeText(trade chartseries.DiamondTrade) string {
	return "전량 " + diamondExitText(trade.Full) + " / 절반 후 본전 손절 " + diamondExitText(trade.Half)
}

func addDiamondDetails(j *jPattern, d *chartData, p chartseries.Pattern, pivots []obPivot, show func(*big.Rat) string) {
	j.VolumeLabel = p.DiamondVolume
	var flags []string
	if j.reversalFlags != "" {
		flags = append(flags, j.reversalFlags)
	}
	if volume := diamondVolumeText[p.DiamondVolume]; volume != "" {
		flags = append(flags, volume)
	}
	if p.DiamondTrades != nil {
		_, second := chartseries.DiamondTargets(p.DiamondEntry, p.Diamond.Height, p.BreakUp)
		j.reversalLevels += " · 2차 목표 " + show(second)
		for i, trade := range p.DiamondTrades {
			flags = append(flags, diamondStopNames[i]+" 기준 "+diamondTradeText(trade))
		}
	}
	if warning := priorDiamondCongestion(d, p, pivots); warning.price != nil {
		j.Congestion = &jDiamondCongestion{Price: exactDecimal(warning.price), Source: warning.source}
		flags = append(flags, "목표 전 선행 매물대 "+show(warning.price)+" ("+diamondCongestionText[warning.source]+")")
	}
	j.reversalFlags = strings.Join(flags, " · ")
}

type jDiamondCongestion struct {
	Price  string `json:"price"`
	Source string `json:"source"`
}

type diamondCongestion struct {
	price  *big.Rat
	source string
}

var diamondCongestionText = map[string]string{
	"pivot_cluster": "확정 피벗 군집",
	"order_block":   "오더블록",
	"fvg":           "FVG",
}

// Consider zones that existed before the first diamond anchor and were still
// open at its breakout close. Later chart bars may not erase the warning.
func priorDiamondCongestion(d *chartData, p chartseries.Pattern, pivots []obPivot) diamondCongestion {
	var nearest diamondCongestion
	if p.DiamondEntry == nil {
		return nearest
	}
	entry, target := p.DiamondEntry, p.Diamond.ShortTarget
	if p.BreakUp {
		target = p.Diamond.LongTarget
	}
	lo, hi := entry, target
	if lo.Cmp(hi) > 0 {
		lo, hi = hi, lo
	}
	consider := func(bottom, top *big.Rat, source string) {
		if top.Cmp(lo) <= 0 || bottom.Cmp(hi) >= 0 {
			return
		}
		near, far := bottom, top
		if !p.BreakUp {
			near, far = top, bottom
		}
		inside := func(price *big.Rat) bool { return price.Cmp(lo) > 0 && price.Cmp(hi) < 0 }
		if !inside(near) {
			near = far
			if !inside(near) {
				near = new(big.Rat).Quo(new(big.Rat).Add(lo, hi), big.NewRat(2, 1))
			}
		}
		if nearest.price == nil || p.BreakUp && near.Cmp(nearest.price) < 0 ||
			!p.BreakUp && near.Cmp(nearest.price) > 0 {
			nearest = diamondCongestion{near, source}
		}
	}
	first, breakout := p.FirstAt.Unix(), p.BreakAt.Unix()
	for i, ob := range d.OB {
		if ob.FormedT < first && (ob.EndT == 0 || ob.EndT > breakout) {
			edges := d.obEdges[i]
			consider(edges.bottom, edges.top, "order_block")
		}
	}
	for i, gap := range d.FVG {
		if gap.ConfirmedT >= first {
			continue
		}
		filled := false
		for _, state := range []fvgState{fvgTouchedBottom, fvgClosedThrough, fvgStopped} {
			if at, ok := gap.First[fvgStateKeys[fvgPriceState(state, gap.Bull)]]; ok && at <= breakout {
				filled = true
				break
			}
		}
		if !filled {
			edges := d.fvgEdges[i]
			consider(edges.bottom, edges.top, "fvg")
		}
	}

	// Two distinct confirmed swing highs (lows for a down break) within
	// 1% of each other define a resistance (support) cluster.
	var prior []obPivot
	for _, pivot := range pivots {
		if pivot.High == p.BreakUp && pivot.Price != nil && !pivot.Confirmed.IsZero() &&
			pivot.BarTime.Before(p.FirstAt) && pivot.Confirmed.Before(p.FirstAt) {
			prior = append(prior, pivot)
		}
	}
	sort.SliceStable(prior, func(i, j int) bool { return prior[i].Price.Cmp(prior[j].Price) < 0 })
	for i := 1; i < len(prior); i++ {
		a, b := prior[i-1], prior[i]
		if a.BarTime.Equal(b.BarTime) {
			continue
		}
		limit := new(big.Rat).Mul(a.Price, big.NewRat(101, 100))
		if b.Price.Cmp(limit) <= 0 {
			consider(a.Price, b.Price, "pivot_cluster")
		}
	}
	return nearest
}
