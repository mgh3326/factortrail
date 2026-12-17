package board

import (
	"math/big"
	"sort"
	"strconv"
	"time"
)

// chartStatusRow is one line of the status panel.
type chartStatusRow struct {
	Name, Kind, Price, Close, Cross, Forming string
}

const noChannelNote = "채널 없음: 확정 고점 2개·저점 1개 필요"

// sessionFourHourNote is why a KR or US 4h chart has none of these: a regular
// session holds two 4h bars, and a run of bars never crosses a session, while a
// pivot takes five bars and an FVG three.
const sessionFourHourNote = "이 주기에서는 제공하지 않음: 피벗·채널·FVG와 피벗으로 만드는 선·패턴. 4시간 봉은 정규장 하루 2개라 계산에 필요한 이어진 봉(3~5개)이 없습니다."

// levelsEachSide is how many confirmed levels above and below the last close the
// status panel shows by default; the rest sit in a collapsed list.
const levelsEachSide = 3

// statusPivot is one confirmed level of the status panel with its price.
type statusPivot struct {
	price *big.Rat
	row   chartStatusRow
}

// lastClose is the exact close of the latest closed bar that has one; nil when
// no closed bar has a known close.
func lastClose(closed []barClose) *big.Rat {
	for i := len(closed) - 1; i >= 0; i-- {
		if closed[i].Close != nil {
			return closed[i].Close
		}
	}
	return nil
}

// nearestLevels keeps the each levels nearest above the last close and the each
// nearest at or below it, in the order given; the rest come back separately. A
// level equal to the close counts as below. With no known close nothing is
// hidden, since there is no side to measure from.
func nearestLevels(rows []statusPivot, last *big.Rat, each int) (near, far []statusPivot) {
	if last == nil {
		return rows, nil
	}
	var above, below []int
	for i, r := range rows {
		if r.price.Cmp(last) > 0 {
			above = append(above, i)
		} else {
			below = append(below, i)
		}
	}
	dist := func(i int) *big.Rat {
		d := new(big.Rat).Sub(rows[i].price, last)
		return d.Abs(d)
	}
	keep := make([]bool, len(rows))
	for _, side := range [][]int{above, below} {
		sort.SliceStable(side, func(a, b int) bool { return dist(side[a]).Cmp(dist(side[b])) < 0 })
		for k := 0; k < len(side) && k < each; k++ {
			keep[side[k]] = true
		}
	}
	for i, r := range rows {
		if keep[i] {
			near = append(near, r)
		} else {
			far = append(far, r)
		}
	}
	return near, far
}

// lineInput is what the status panel reads from the chart's bars.
type lineInput struct {
	bars       []chartBar
	slots      []int // slot of bars[i]
	continuous bool
	step       time.Duration
	now        time.Time
	tf         string
	currency   string
}

// closeOf is the exact close of a bar the chart may count; a bar without
// prices, or only partly covered by stored minutes, is unknown.
func closeOf(b chartBar) *big.Rat {
	if !b.Known || b.Partial {
		return nil
	}
	r, ok := exactPrice(b.CloseS)
	if !ok {
		return nil
	}
	return r
}

// closedTimeline lists every closed slot up to now (ascending) and the slot
// still forming. For a continuous (crypto) series a slot with no stored bar is
// an unknown close; for kr and us only stored bars are slots.
func closedTimeline(in lineInput) (closed []barClose, forming *barClose) {
	if len(in.bars) == 0 {
		return nil, nil
	}
	if !in.continuous {
		for i, b := range in.bars {
			switch {
			case !b.At.Add(in.step).After(in.now):
				closed = append(closed, barClose{Idx: in.slots[i], At: b.At, Close: closeOf(b)})
			case !b.At.After(in.now):
				forming = &barClose{Idx: in.slots[i], At: b.At, Close: closeOf(b)}
			}
		}
		return closed, forming
	}
	first := in.bars[0].At
	if in.now.Before(first) {
		return nil, nil
	}
	byIdx := make(map[int]chartBar, len(in.bars))
	for i, b := range in.bars {
		byIdx[in.slots[i]] = b
	}
	k := int(in.now.Sub(first) / in.step)
	for idx := 0; idx < k; idx++ {
		bc := barClose{Idx: idx, At: first.Add(time.Duration(idx) * in.step)}
		if b, ok := byIdx[idx]; ok {
			bc.Close = closeOf(b)
		}
		closed = append(closed, bc)
	}
	f := barClose{Idx: k, At: first.Add(time.Duration(k) * in.step)}
	if b, ok := byIdx[k]; ok {
		f.Close = closeOf(b)
	}
	return closed, &f
}

func ratFloat(r *big.Rat) float64 {
	f, _ := r.Float64()
	return f
}

// statusPanel judges lines against the closed bars of one chart.
type statusPanel struct {
	in      lineInput
	closed  []barClose
	forming *barClose
	Head    string
}

func newStatusPanel(in lineInput) statusPanel {
	p := statusPanel{in: in}
	p.closed, p.forming = closedTimeline(in)
	p.Head = "마감된 봉이 아직 없어 모든 선이 불명입니다"
	if len(p.closed) > 0 {
		last := p.closed[len(p.closed)-1]
		p.Head = "기준 마감 봉 " + chartTime(last.At, in.tf) + " KST 시작"
		if last.Close == nil {
			p.Head += " · 이 봉의 종가를 알 수 없어 불명"
		}
	}
	return p
}

// row judges one line: high lines break out upward, low lines downward, and
// only bars after slot start count for the breakout.
func (p statusPanel) row(name, kind string, line func(int) *big.Rat, high bool, start int) chartStatusRow {
	in := p.in
	st := lineStatus(line, high, start, p.closed, p.forming)
	row := chartStatusRow{Name: name, Kind: kind, Price: "불명", Close: sideUnknown, Cross: "돌파 없음"}
	if st.Price != nil {
		row.Price = displayNumber(ratString(st.Price), in.currency, displayPrice)
	}
	switch st.Side {
	case sideAbove:
		row.Close = "마감 위"
	case sideBelow:
		row.Close = "마감 아래"
	case sideEqual:
		row.Close = sideEqual
	}
	if st.Side != sideUnknown {
		row.Close += " · 종가 " + displayNumber(ratString(st.Latest.Close), in.currency, displayPrice)
	}
	if core := p.crossCore(st, high); core != "" {
		row.Cross = core
	}
	if st.Unknown > 0 {
		row.Cross += p.unknownNote(st)
	}
	row.Forming = "형성 중 봉 없음"
	if st.Forming != "" {
		row.Forming = "형성 중: " + st.Forming
	}
	return row
}

// crossCore is the first-breakout text of one direction; empty when the line
// was not crossed.
func (p statusPanel) crossCore(st lineState, high bool) string {
	if !st.Crossed {
		return ""
	}
	way := "위로 마감"
	if !high {
		way = "아래로 마감"
	}
	text := "첫 돌파 " + chartTime(st.CrossAt, p.in.tf) + " KST 봉 (" + way + ")"
	if st.Reentered {
		text += " · 돌파 후 재진입 " + chartTime(st.ReenterAt, p.in.tf) + " KST 봉"
	}
	return text
}

func (p statusPanel) unknownNote(st lineState) string {
	return " · 불명 봉 " + strconv.Itoa(st.Unknown) + "개는 판단에서 제외"
}
