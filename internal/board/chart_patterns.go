package board

import (
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

// Pattern overlay of the chart (hk 8985): chartseries.DetectPatterns decides
// every anchor, level and state; this file only turns the result into the
// JSON the browser draws and the rows of the list under the status panel.

// jPattern is one pattern-v1 candidate. Times are Unix seconds; anchor times
// are bar opens while FormedT/StateT are the rule's own event times (a close
// for FormedT). BadgeT is the plotted slot that carries the state badge.
type jPattern struct {
	Kind     string `json:"kind"`
	Rule     string `json:"rule"`
	State    string `json:"state"`
	Rejected string `json:"rejected,omitempty"`
	Faded    bool   `json:"faded,omitempty"`

	FirstT  int64   `json:"first_t"`
	MidT    int64   `json:"mid_t"`
	SecondT int64   `json:"second_t"`
	HandleT int64   `json:"handle_t,omitempty"`
	FirstY  float64 `json:"first_y"`
	MidY    float64 `json:"mid_y"`
	SecondY float64 `json:"second_y"`
	HandleY float64 `json:"handle_y,omitempty"`

	Neck  string  `json:"neck"`
	NeckY float64 `json:"neck_y"`
	NeckT int64   `json:"neck_t"` // where the neckline starts
	Stop  string  `json:"stop,omitempty"`
	StopY float64 `json:"stop_y,omitempty"`
	Min   string  `json:"min_target,omitempty"`
	MinY  float64 `json:"min_y,omitempty"`
	Max   string  `json:"max_target,omitempty"`
	MaxY  float64 `json:"max_y,omitempty"`
	Ratio string  `json:"ratio,omitempty"` // handle ratio, two decimals

	DoubleBands []jDoubleBand `json:"double_bands,omitempty"`
	Retest      string        `json:"retest,omitempty"`
	VolSeq      bool          `json:"vol_seq_ok,omitempty"`
	VolUnknown  bool          `json:"vol_unknown,omitempty"`

	FormedT int64  `json:"formed_t"`
	BadgeT  int64  `json:"badge_t,omitempty"`
	ToT     int64  `json:"to_t"`
	Badge   string `json:"badge"`
	Label   string `json:"label"`
	Title   string `json:"title"`

	ContinuationDown bool               `json:"continuation_down,omitempty"`
	Boundaries       [][2]jDiamondPoint `json:"boundaries,omitempty"`
	BreakT           int64              `json:"break_t,omitempty"`

	VolumeLabel string              `json:"volume_label,omitempty"`
	Congestion  *jDiamondCongestion `json:"congestion,omitempty"`

	rr         rrLevels
	listLevels rrLevels
	listBroken bool
	neckline   *big.Rat
	// secondAt is the detector's second anchor time even when it carries no
	// price (continuation flags and pennants).
	secondAt         time.Time
	diamond          *chartseries.DiamondPriceLevels
	headAndShoulders *chartseries.HeadAndShouldersLevels
	lines            *chartseries.LinePatternLevels
	continuation     *chartseries.ContinuationLevels
	reversalLevels   string
	reversalFlags    string
	source           chartseries.Pattern // what the detector returned
}

type jDoubleBand struct {
	From    int64   `json:"from"`
	To      int64   `json:"to"`
	Extreme float64 `json:"extreme"`
	Edge    float64 `json:"edge"`
	Label   string  `json:"label"`
}

var doubleCombinationText = map[string]string{
	"adam_adam": "아담&아담", "adam_eve": "아담&이브",
	"eve_adam": "이브&아담", "eve_eve": "이브&이브", chartseries.DoubleAmbiguous: "판단 보류",
}

type jDiamondPoint struct {
	Time  int64   `json:"time"`
	Value float64 `json:"value"`
}

// chartPatternRow is one line of the pattern list under the status panel.
type chartPatternRow struct {
	Kind, Formed, Anchors, Neck, Levels, State, Flags string
}

var patKindText = map[string]string{
	chartseries.PatternDoubleTop:               "이중 천장",
	chartseries.PatternDoubleBottom:            "이중 바닥",
	chartseries.PatternCup:                     "컵앤핸들",
	chartseries.PatternDiamondTop:              "다이아몬드 천장",
	chartseries.PatternDiamondBottom:           "다이아몬드 바닥",
	chartseries.PatternHeadAndShoulders:        "머리어깨",
	chartseries.PatternInverseHeadAndShoulders: "역머리어깨",
	chartseries.PatternAscendingTriangle:       "상승 삼각형",
	chartseries.PatternDescendingTriangle:      "하락 삼각형",
	chartseries.PatternSymmetricalTriangle:     "대칭 삼각형",
	chartseries.PatternRisingWedge:             "상승 쐐기",
	chartseries.PatternFallingWedge:            "하락 쐐기",
	chartseries.PatternRectangle:               "박스",
	chartseries.PatternFlag:                    "깃발",
	chartseries.PatternPennant:                 "페넌트",
}

var patBiasText = map[string]string{"up": "상승", "down": "하락", "neutral": "중립"}

var patStateText = map[string]string{
	chartseries.PatBrokenUp:        "상단 종가 돌파",
	chartseries.PatBrokenDown:      "하단 종가 돌파",
	chartseries.PatTargetReached:   "목표 도달",
	chartseries.PatForming:         "형성 중(넥라인 미접촉)",
	chartseries.PatTouched:         "넥라인 접촉(종가 미돌파)",
	chartseries.PatConfirmed:       "넥라인 종가 돌파 확정",
	chartseries.PatHeld:            "돌파 유지",
	chartseries.PatReclaimed:       "넥라인 회복",
	chartseries.PatInvalid:         "무효(극점 넘는 종가)",
	chartseries.PatWaitingBreakout: "돌파 대기",
	chartseries.PatBreakTouch:      "고가 돌파(진입1)",
	chartseries.PatBreakClose:      "종가 돌파(진입1)",
	chartseries.PatRetestFilled:    "리테스트 채움(진입2)",
	chartseries.PatRetestUnfilled:  "리테스트 없이 마감",
	chartseries.PatInvalidated:     "무효(손잡이 저점 이탈)",
	chartseries.PatStopped:         "손절 도달",
	chartseries.PatLate:            "늦은 돌파",
	chartseries.PatExpired:         "돌파 없이 종료",
	chartseries.PatMinHit:          "1차 목표 도달",
	chartseries.PatMaxHit:          "2차 목표 도달",
	chartseries.PatAmbiguous:       "불명(같은 봉 손절·목표)",
	chartseries.PatRejectedTrend:   "반려 · 선행 추세 없음",
	chartseries.PatRejectedV:       "반려 · V자(다리·바닥 부족)",
	chartseries.PatRejectedHandle:  "반려 · 손잡이 비율 0.5 초과",
}

// patBadgeText is the short badge the chart tags at the deciding bar.
var patBadgeText = map[string]string{
	chartseries.PatBrokenUp:        "상단 돌파",
	chartseries.PatBrokenDown:      "하단 돌파",
	chartseries.PatTargetReached:   "목표 도달",
	chartseries.PatForming:         "형성",
	chartseries.PatTouched:         "접촉",
	chartseries.PatConfirmed:       "확정",
	chartseries.PatHeld:            "유지",
	chartseries.PatReclaimed:       "회복",
	chartseries.PatInvalid:         "무효",
	chartseries.PatWaitingBreakout: "대기",
	chartseries.PatBreakTouch:      "고가돌파",
	chartseries.PatBreakClose:      "종가돌파",
	chartseries.PatRetestFilled:    "리테스트",
	chartseries.PatRetestUnfilled:  "리테스트없음",
	chartseries.PatInvalidated:     "무효",
	chartseries.PatStopped:         "손절",
	chartseries.PatLate:            "늦은돌파",
	chartseries.PatExpired:         "만료",
	chartseries.PatMinHit:          "1차도달",
	chartseries.PatMaxHit:          "2차도달",
	chartseries.PatAmbiguous:       "불명",
	chartseries.PatRejectedTrend:   "반려",
	chartseries.PatRejectedV:       "반려",
	chartseries.PatRejectedHandle:  "반려",
}

// patTerminal states end the drawn lines at the deciding bar instead of the
// last slot.
var patTerminal = map[string]bool{
	chartseries.PatInvalid: true, chartseries.PatInvalidated: true,
	chartseries.PatStopped: true, chartseries.PatAmbiguous: true, chartseries.PatLate: true, chartseries.PatExpired: true,
}

// addPatterns fills d.Patterns and the list rows of v.
func addPatterns(v *chartView, d *chartData, pats []chartseries.Pattern,
	slotOf map[int64]int, slotTime func(int) time.Time, confirmSlot func(time.Time) int, n int, currency, tf string, pivots ...obPivot) {
	if len(pats) == 0 {
		return
	}
	show := func(r *big.Rat) string {
		if r == nil {
			return "—"
		}
		return displayNumber(ratString(r), currency, displayPrice)
	}
	slotAt := func(t time.Time) (int, bool) {
		s, ok := slotOf[t.Unix()]
		return s, ok
	}
	// formedSlot is the slot of the bar whose close formed the pattern.
	formedSlot := func(t time.Time) (int, bool) {
		s := confirmSlot(t) - 1
		if s < 0 || s >= n {
			return 0, false
		}
		return s, true
	}
	for _, p := range pats {
		j := jPattern{
			Kind: p.Kind, Rule: p.Rule, State: p.State, Rejected: p.Rejected,
			Faded: p.Rejected != "" || patTerminal[p.State],
			NeckT: slotTime(0).Unix(), ToT: slotTime(n - 1).Unix(),
			Label: patKindText[p.Kind] + " · " + patternStateText(p.Kind, p.State),
			Badge: patBadgeText[p.State], secondAt: p.SecondAt, source: p,
		}
		if p.Diamond != nil {
			j.diamond = p.Diamond
			j.FirstT = p.FirstAt.Unix()
			j.Neck = "—"
			l := p.Diamond
			for _, edge := range []chartseries.DiamondLine{l.UpperLeft, l.UpperRight, l.LowerLeft, l.LowerRight} {
				j.Boundaries = append(j.Boundaries, [2]jDiamondPoint{
					{edge[0].At.Unix(), ratFloat(edge[0].Price)},
					{edge[1].At.Unix(), ratFloat(edge[1].Price)},
				})
			}
			j.reversalLevels = "높이 " + show(l.Height)
			if !p.BreakAt.IsZero() {
				j.BreakT = p.BreakAt.Unix()
				edge, target, apex, swing := l.LowerRight, l.ShortTarget, l.ShortApexStop, l.ShortSwingStop
				if p.BreakUp {
					edge, target, apex, swing = l.UpperRight, l.LongTarget, l.LongApexStop, l.LongSwingStop
				}
				j.neckline = edge.PriceAt(p.BreakAt)
				j.Neck = show(j.neckline)
				j.reversalLevels += " · 목표 " + show(target) + " · 꼭지점 손절 " + show(apex) + " · 스윙 손절 " + show(swing)
				j.reversalFlags = "돌파 " + chartTime(p.BreakAt, tf) + " KST"
				if !p.PullbackAt.IsZero() {
					j.reversalFlags += " · 경계선 되돌림 " + chartTime(p.PullbackAt, tf) + " KST"
				}
			}
			addDiamondDetails(&j, d, p, pivots, show)
		}
		if l := p.Lines; l != nil {
			j.lines = l
			j.FirstT = p.FirstAt.Unix()
			j.Neck = "—"
			end := slotTime(n - 1)
			if !p.BreakAt.IsZero() {
				end = p.BreakAt
			} else if !l.Apex.IsZero() && end.After(l.Apex) {
				end = l.Apex
			}
			for _, edge := range []chartseries.DiamondLine{l.Upper, l.Lower} {
				j.Boundaries = append(j.Boundaries, [2]jDiamondPoint{
					{edge[0].At.Unix(), ratFloat(edge[0].Price)},
					{end.Unix(), ratFloat(edge.PriceAt(end))},
				})
			}
			j.reversalLevels = "높이 " + show(l.Height)
			if !p.BreakAt.IsZero() {
				j.BreakT = p.BreakAt.Unix()
				edge := l.Upper
				if !p.BreakUp {
					edge = l.Lower
				}
				j.neckline = edge.PriceAt(p.BreakAt)
				j.Neck = show(j.neckline)
				j.reversalLevels += " · 목표 " + show(l.Target) + " · 피벗 손절 " + show(l.PivotStop) + " · 반대선 손절 " + show(l.LineStop)
				j.reversalFlags = "돌파 " + chartTime(p.BreakAt, tf) + " KST · 편향 " + patBiasText[l.Bias]
				if l.Bias == "neutral" {
					j.reversalFlags += " · 방향 중립"
				} else if l.BreakWithBias {
					j.reversalFlags += " · 편향 일치"
				} else {
					j.reversalFlags += " · 편향 반대"
				}
				if !p.PullbackAt.IsZero() {
					j.reversalFlags += " · 경계선 되돌림 " + chartTime(p.PullbackAt, tf) + " KST"
				}
			}
		}
		if l := p.Continuation; l != nil {
			j.continuation = l
			j.ContinuationDown = !l.Up
			end := p.SecondAt
			if !p.BreakAt.IsZero() {
				end = p.BreakAt
			}
			j.Boundaries = [][2]jDiamondPoint{{
				{p.FirstAt.Unix(), ratFloat(p.First)},
				{p.MiddleAt.Unix(), ratFloat(p.Middle)},
			}}
			for _, edge := range []chartseries.DiamondLine{l.Upper, l.Lower} {
				first := jDiamondPoint{edge[0].At.Unix(), ratFloat(edge[0].Price)}
				// The chart spaces bars by slot. Split the line where the
				// time elapsed per slot changes, preserving the anchor prices.
				from, fromVisible := slotAt(edge[0].At)
				to, toVisible := slotAt(end)
				if fromVisible && toVisible && to > from {
					step := slotTime(from + 1).Sub(slotTime(from))
					for slot := from + 1; slot < to; slot++ {
						at := slotTime(slot)
						nextStep := slotTime(slot + 1).Sub(at)
						if nextStep != step {
							point := jDiamondPoint{at.Unix(), ratFloat(edge.PriceAt(at))}
							j.Boundaries = append(j.Boundaries, [2]jDiamondPoint{first, point})
							first, step = point, nextStep
						}
					}
				} else {
					// An anchor can precede the visible chart window.
					for slot := confirmSlot(edge[0].At); slot < n && slotTime(slot).Before(end); slot++ {
						at := slotTime(slot)
						if at.After(edge[0].At) {
							point := jDiamondPoint{at.Unix(), ratFloat(edge.PriceAt(at))}
							j.Boundaries = append(j.Boundaries, [2]jDiamondPoint{first, point})
							first = point
						}
					}
				}
				j.Boundaries = append(j.Boundaries, [2]jDiamondPoint{first, {end.Unix(), ratFloat(edge.PriceAt(end))}})
			}
			edge, side := l.Upper, "long"
			j.reversalFlags = "상승"
			if !l.Up {
				edge, side = l.Lower, "short"
				j.reversalFlags = "하락"
			}
			j.neckline = edge.PriceAt(end)
			j.Neck = show(j.neckline)
			j.reversalLevels = "깃대 길이 " + show(l.PoleLength)
			if !p.BreakAt.IsZero() {
				j.BreakT = p.BreakAt.Unix()
				j.reversalLevels += " · 목표 " + show(l.Target) + " · 반대선 손절 " + show(l.BoundaryStop) + " · 중간값 손절 " + show(l.MidpointStop)
				j.reversalFlags += " · 돌파 " + chartTime(p.BreakAt, tf) + " KST"
				if !p.PullbackAt.IsZero() {
					j.reversalFlags += " · 경계선 되돌림 " + chartTime(p.PullbackAt, tf) + " KST"
				}
				if p.State == chartseries.PatBrokenUp || p.State == chartseries.PatBrokenDown {
					j.rr = rrLevels{Side: side, Entry: exactDecimal(l.Entry), Stop: exactDecimal(l.BoundaryStop), Target: exactDecimal(l.Target)}
				}
			}
		}
		if l := p.HeadAndShoulders; l != nil {
			j.headAndShoulders = l
			end := slotTime(n - 1)
			j.reversalLevels = "높이 " + show(l.Height) + " · 오른쪽 어깨 손절 " + show(l.ShoulderStop) + " · 머리 손절 " + show(l.HeadStop)
			if !p.BreakAt.IsZero() {
				end = p.BreakAt
				j.BreakT = end.Unix()
				j.reversalLevels += " · 목표 " + show(l.Target)
				j.reversalFlags = "돌파 " + chartTime(end, tf) + " KST"
				if !p.PullbackAt.IsZero() {
					j.reversalFlags += " · 넥라인 되돌림 " + chartTime(p.PullbackAt, tf) + " KST"
				}
			}
			j.neckline = l.Neckline.PriceAt(end)
			j.Neck = show(j.neckline)
			point := func(at time.Time, price *big.Rat) jDiamondPoint {
				return jDiamondPoint{at.Unix(), ratFloat(price)}
			}
			leftNeck := point(l.Neckline[0].At, l.Neckline[0].Price)
			rightNeck := point(l.Neckline[1].At, l.Neckline[1].Price)
			head := point(p.MiddleAt, p.Middle)
			j.Boundaries = [][2]jDiamondPoint{
				{point(p.FirstAt, p.First), leftNeck},
				{leftNeck, head},
				{head, rightNeck},
				{rightNeck, point(p.SecondAt, p.Second)},
			}
			// The neckline runs through every chart slot from the first
			// anchor to the end bar, each point at Neckline.PriceAt(slot time);
			// it is drawn on bar slots, not clock time, so daily gaps do not
			// move the line off the bars.
			if end.After(l.Neckline[0].At) {
				startSlot := confirmSlot(l.Neckline[0].At)
				endSlot := n - 1
				if !p.BreakAt.IsZero() {
					if s, ok := slotAt(end); ok {
						endSlot = s
					} else {
						endSlot = min(confirmSlot(end)-1, n-1)
					}
				}
				if startSlot < endSlot && endSlot < n {
					neckAt := func(slot int) jDiamondPoint {
						at := slotTime(slot)
						return jDiamondPoint{at.Unix(), ratFloat(l.Neckline.PriceAt(at))}
					}
					for slot := startSlot; slot < endSlot; slot++ {
						j.Boundaries = append(j.Boundaries, [2]jDiamondPoint{
							neckAt(slot), neckAt(slot + 1),
						})
					}
				}
			}
		}
		if p.Neckline != nil {
			j.Neck, j.NeckY = show(p.Neckline), ratFloat(p.Neckline)
			j.neckline = new(big.Rat).Set(p.Neckline)
		}
		mark := func(t time.Time, price *big.Rat) (int64, float64) {
			if price == nil {
				return 0, 0
			}
			return t.Unix(), ratFloat(price)
		}
		if p.Diamond == nil {
			j.FirstT, j.FirstY = mark(p.FirstAt, p.First)
		}
		j.MidT, j.MidY = mark(p.MiddleAt, p.Middle)
		j.SecondT, j.SecondY = mark(p.SecondAt, p.Second)
		j.HandleT, j.HandleY = mark(p.HandleAt, p.Handle)
		// The neckline starts at the middle pivot of a double pattern and at
		// the right rim of a cup; stop and targets span the cup's right side.
		neckStart := p.SecondAt
		if p.Kind != chartseries.PatternCup {
			neckStart = p.MiddleAt
		}
		if s, ok := slotAt(neckStart); ok {
			j.NeckT = slotTime(s).Unix()
		}
		if p.Stop != nil {
			j.Stop, j.StopY = show(p.Stop), ratFloat(p.Stop)
		}
		if p.MinTarget != nil {
			j.Min, j.MinY = show(p.MinTarget), ratFloat(p.MinTarget)
		}
		if p.MaxTarget != nil {
			j.Max, j.MaxY = show(p.MaxTarget), ratFloat(p.MaxTarget)
		}
		if p.HandleRatio != nil {
			j.Ratio = strconv.FormatFloat(ratFloat(p.HandleRatio), 'f', 2, 64)
		}
		if p.Double != nil {
			j.Label += " · " + doubleCombinationText[p.Double.Combination]
			for i, swing := range []chartseries.DoubleSwing{p.Double.First, p.Double.Second} {
				label := map[string]string{chartseries.DoubleAdam: "V", chartseries.DoubleEve: "U", chartseries.DoubleAmbiguous: "?"}[swing.Shape]
				extreme := j.FirstY
				if i == 1 {
					extreme = j.SecondY
				}
				j.DoubleBands = append(j.DoubleBands, jDoubleBand{swing.From.Unix(), swing.To.Unix(), extreme, ratFloat(swing.Band), label})
			}
		}
		if !j.Faded && (p.Kind == chartseries.PatternCup || p.Double != nil) && p.Neckline != nil && p.Stop != nil && p.MinTarget != nil {
			side := "long"
			if p.Kind == chartseries.PatternDoubleTop {
				side = "short"
			}
			j.rr = rrLevels{Side: side, Entry: exactDecimal(p.Neckline), Stop: exactDecimal(p.Stop), Target: exactDecimal(p.MinTarget), Target2: exactDecimal(p.MaxTarget)}
		}
		j.listBroken = !p.BreakAt.IsZero()
		j.listLevels = rrLevels{Side: "long", Stop: exactDecimal(p.Stop), Target: exactDecimal(p.MinTarget), Target2: exactDecimal(p.MaxTarget)}
		switch p.Kind {
		case chartseries.PatternDoubleTop, chartseries.PatternDoubleBottom:
			j.listBroken = !p.ConfirmedAt.IsZero()
			if p.Kind == chartseries.PatternDoubleTop {
				j.listLevels.Side = "short"
			}
			if p.Double == nil && p.First != nil && p.Second != nil && p.Neckline != nil {
				near, far := p.First, p.Second
				if near.Cmp(far) > 0 {
					near, far = far, near
				}
				stop := near
				depth := new(big.Rat).Sub(p.Neckline, far)
				if p.Kind == chartseries.PatternDoubleTop {
					j.listLevels.Side = "short"
					stop = far
					depth.Sub(near, p.Neckline)
				}
				j.listLevels.Stop = exactDecimal(stop)
				j.listLevels.Target = exactDecimal(projectedPatternTarget(p.Neckline, depth, j.listLevels.Side))
			}
		case chartseries.PatternHeadAndShoulders:
			j.listLevels.Side = "short"
		case chartseries.PatternDiamondTop, chartseries.PatternDiamondBottom,
			chartseries.PatternAscendingTriangle, chartseries.PatternDescendingTriangle, chartseries.PatternSymmetricalTriangle,
			chartseries.PatternRisingWedge, chartseries.PatternFallingWedge, chartseries.PatternRectangle:
			if !p.BreakUp {
				j.listLevels.Side = "short"
			}
		}
		j.Retest, j.VolSeq, j.VolUnknown = p.Retest, p.VolSeqOK, p.VolUnknown
		j.FormedT = p.FormedAt.Unix()
		if s, ok := slotAt(p.StateAt); ok {
			j.BadgeT = slotTime(s).Unix()
			if patTerminal[p.State] {
				j.ToT = j.BadgeT
			}
		} else if s, ok := formedSlot(p.FormedAt); ok {
			j.BadgeT = slotTime(s).Unix()
		}
		var title strings.Builder
		title.WriteString(patKindText[p.Kind] + " " + p.Rule + " · " + patternStateText(p.Kind, p.State))
		if p.Diamond == nil && p.Lines == nil && p.Continuation == nil {
			title.WriteString(" · 넥라인 " + j.Neck)
			if p.Double != nil {
				title.WriteString(" · " + doubleCombinationText[p.Double.Combination])
			}
		}
		if p.StateAt.IsZero() {
			title.WriteString(" · " + chartTime(p.FormedAt, tf) + " KST 확정")
		}
		if p.Retest != "" {
			title.WriteString(" · 리테스트 " + patRetestText[p.Retest])
		}
		if p.VolSeqOK {
			title.WriteString(" · 거래량 순서 충족")
		}
		if p.VolUnknown {
			title.WriteString(" · 거래량 미확인")
		}
		if volume := diamondVolumeText[j.VolumeLabel]; volume != "" {
			title.WriteString(" · " + volume)
			j.Badge += " · " + volume
		}
		if j.Congestion != nil {
			price, _ := exactPrice(j.Congestion.Price)
			title.WriteString(" · 목표 전 선행 매물대 " + show(price) + " (" + diamondCongestionText[j.Congestion.Source] + ")")
		}
		j.Title = title.String()
		d.Patterns = append(d.Patterns, j)
		if v.Practice != nil && (p.Neckline != nil || p.HeadAndShoulders != nil) {
			at := slotTime(n - 1)
			price := p.Neckline
			if p.HeadAndShoulders != nil {
				price = p.HeadAndShoulders.Neckline.PriceAt(at)
			}
			key := fmt.Sprintf("neckline:%s:%d:%d:%d:%d", p.Kind, p.FirstAt.Unix(), p.MiddleAt.Unix(), p.SecondAt.Unix(), p.HandleAt.Unix())
			v.Practice.Fakeout.addBoundary(key, "neckline", "line",
				patKindText[p.Kind]+" 넥라인 "+chartTime(neckStart, tf)+" · "+exactDecimal(price), p.FormedAt, v.Practice.Fakeout.cutoff, price)
		}
	}
	// The list: every detected pattern, newest first.
	for i := len(pats) - 1; i >= 0; i-- {
		v.PatternRows = append(v.PatternRows, patternRow(pats[i], d.Patterns[i], currency, tf))
	}
}

var patRetestText = map[string]string{
	"filled": "채움", "unfilled": "미충족", "pending": "대기",
}

func patternRow(p chartseries.Pattern, j jPattern, currency, tf string) chartPatternRow {
	show := func(r *big.Rat) string {
		if r == nil {
			return "—"
		}
		return displayNumber(ratString(r), currency, displayPrice)
	}
	row := chartPatternRow{Kind: patKindText[p.Kind], State: patternStateText(p.Kind, p.State), Neck: j.Neck}
	row.Formed = chartTime(p.FormedAt, tf) + " KST"
	if l := p.Lines; l != nil {
		row.Anchors = "상단 " + show(l.Upper[0].Price) + "→" + show(l.Upper[1].Price) +
			" · 하단 " + show(l.Lower[0].Price) + "→" + show(l.Lower[1].Price)
		row.Levels, row.Flags = j.reversalLevels, j.reversalFlags
		if row.Flags == "" {
			row.Flags = "—"
		}
		return row
	}
	if p.Diamond != nil {
		row.Anchors = "최고점 " + show(p.Diamond.ShortApexStop) + " · 최저점 " + show(p.Diamond.LongApexStop)
		row.Levels, row.Flags = j.reversalLevels, j.reversalFlags
		if row.Flags == "" {
			row.Flags = "—"
		}
		return row
	}
	if p.Continuation != nil {
		row.Anchors = "깃대 " + show(p.First) + " → " + show(p.Middle)
		row.Levels, row.Flags = j.reversalLevels, j.reversalFlags
		return row
	}
	if p.HeadAndShoulders != nil {
		row.Anchors = "왼쪽 어깨 " + show(p.First) + " · 머리 " + show(p.Middle) + " · 오른쪽 어깨 " + show(p.Second)
		row.Levels, row.Flags = j.reversalLevels, j.reversalFlags
		if row.Flags == "" {
			row.Flags = "—"
		}
		return row
	}
	first, mid, second := "고점", "저점", "고점"
	if p.Kind == chartseries.PatternDoubleBottom {
		first, mid, second = "저점", "고점", "저점"
	} else if p.Kind == chartseries.PatternCup {
		first, mid, second = "림", "바닥", "림"
	}
	anchors := first + " " + show(p.First) + " · " + mid + " " + show(p.Middle) + " · " + second + " " + show(p.Second)
	if p.Handle != nil {
		anchors += " · 손잡이 " + show(p.Handle)
	}
	row.Anchors = anchors
	switch {
	case p.Double != nil:
		row.Levels = "손절 " + j.Stop + " · 최소 " + j.Min + " · 최대 " + j.Max
	case p.Kind == chartseries.PatternCup && p.Stop != nil:
		row.Levels = "손절 " + j.Stop + " · 1차 " + j.Min + " · 2차 " + j.Max + " · 비율 " + j.Ratio
	case p.Kind == chartseries.PatternCup:
		row.Levels = "손잡이 없음 · 1차 " + j.Min + " · 2차 " + j.Max
	default:
		row.Levels = "—"
	}
	var flags []string
	if p.Double != nil {
		flags = append(flags, doubleCombinationText[p.Double.Combination])
	}
	if p.Retest != "" {
		flags = append(flags, "리테스트 "+patRetestText[p.Retest])
	}
	if p.VolSeqOK {
		flags = append(flags, "거래량 순서 충족")
	}
	if p.VolUnknown {
		flags = append(flags, "거래량 미확인")
	}
	row.Flags = "—"
	if len(flags) > 0 {
		row.Flags = strings.Join(flags, " · ")
	}
	return row
}

func patternStateText(kind, state string) string {
	if state == chartseries.PatForming {
		switch kind {
		case chartseries.PatternDiamondTop, chartseries.PatternDiamondBottom,
			chartseries.PatternHeadAndShoulders, chartseries.PatternInverseHeadAndShoulders,
			chartseries.PatternAscendingTriangle, chartseries.PatternDescendingTriangle,
			chartseries.PatternSymmetricalTriangle, chartseries.PatternRisingWedge,
			chartseries.PatternFallingWedge, chartseries.PatternRectangle,
			chartseries.PatternFlag, chartseries.PatternPennant:
			return "형성 중"
		}
	}
	return patStateText[state]
}
