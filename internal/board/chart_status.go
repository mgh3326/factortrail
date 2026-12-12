package board

import (
	"math/big"
	"sort"
	"strconv"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// chartChannel is one drawn line of the mechanical channel.
type chartChannel struct {
	X1, Y1, X2, Y2, LabelY px
	Kind                   string // upper | lower
	Label                  string
}

// chartStatusRow is one line of the status panel.
type chartStatusRow struct {
	Name, Kind, Price, Close, Cross, Forming string
}

const noChannelNote = "채널 없음: 확정 고점 2개·저점 1개 필요"

// lineInput is what the status panel and the channel read from the layout.
type lineInput struct {
	bars       []chartBar
	slots      []int // slot of bars[i]
	slotOf     map[int64]int
	n          int
	continuous bool
	step       time.Duration
	now        time.Time
	tf         string
	currency   string
	pivots     []autotrader.PivotRow
	yOf        func(float64) float64
	slotW      float64
}

func slotX(xOf func(int) float64, slot int, slotW float64) float64 { return xOf(slot) + slotW/2 }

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

// addLineStatus draws the mechanical channel and fills the status panel.
func addLineStatus(v *chartView, in lineInput, xOf func(int) float64) {
	closed, forming := closedTimeline(in)
	v.StatusHead = "마감된 봉이 아직 없어 모든 선이 불명입니다"
	if len(closed) > 0 {
		last := closed[len(closed)-1]
		v.StatusHead = "기준 마감 봉 " + chartTime(last.At, in.tf) + " KST 시작"
		if last.Close == nil {
			v.StatusHead += " · 이 봉의 종가를 알 수 없어 불명"
		}
	}
	judged := func(name, kind string, line func(int) *big.Rat, high bool, start int) chartStatusRow {
		st := lineStatus(line, high, start, closed, forming)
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
		if st.Crossed {
			way := "위로 마감"
			if !high {
				way = "아래로 마감"
			}
			row.Cross = "첫 돌파 " + chartTime(st.CrossAt, in.tf) + " KST 봉 (" + way + ")"
			if st.Reentered {
				row.Cross += " · 돌파 후 재진입 " + chartTime(st.ReenterAt, in.tf) + " KST 봉"
			}
		}
		if st.Unknown > 0 {
			row.Cross += " · 불명 봉 " + strconv.Itoa(st.Unknown) + "개는 판단에서 제외"
		}
		row.Forming = "형성 중 봉 없음"
		if st.Forming != "" {
			row.Forming = "형성 중: " + st.Forming
		}
		return row
	}

	type pivotRow struct {
		price *big.Rat
		row   chartStatusRow
	}
	var rows []pivotRow
	var points []pivotPoint
	for _, p := range in.pivots {
		if p.Provisional || p.Price == nil {
			continue
		}
		price, ok := exactPrice(*p.Price)
		if !ok {
			continue
		}
		high := p.Kind == autotrader.PivotRowKind("high")
		start, inWindow := in.slotOf[p.BarTime.Unix()]
		if !inWindow {
			start = -1
		} else {
			points = append(points, pivotPoint{Idx: start, High: high, Price: price})
		}
		name, kind := "확정 저점 ", "low"
		if high {
			name, kind = "확정 고점 ", "high"
		}
		name += displayNumber(*p.Price, in.currency, displayPrice) + " · " + chartTime(p.BarTime, in.tf) + " KST 봉"
		rows = append(rows, pivotRow{price, judged(name, kind, func(int) *big.Rat { return price }, high, start)})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].price.Cmp(rows[j].price) > 0 })
	for _, r := range rows {
		v.StatusRows = append(v.StatusRows, r.row)
	}

	ch, ok := channelV1(points)
	if !ok {
		v.ChannelNote = noChannelNote
		return
	}
	dir := "하락"
	if ch.Rising {
		dir = "상승"
	}
	v.Channel.Rule = channelRule
	v.Channel.Title = dir + " 채널 · " + channelRule + " · " + ch.Basis
	x1, xN := slotX(xOf, ch.First, in.slotW), slotX(xOf, in.n-1, in.slotW)
	for _, l := range []struct {
		kind, name string
		line       priceLine
		high       bool
	}{{"upper", "채널 상단", ch.Upper, true}, {"lower", "채널 하단", ch.Lower, false}} {
		y1, yN := in.yOf(ratFloat(l.line.At(ch.First))), in.yOf(ratFloat(l.line.At(in.n-1)))
		right := float64(v.Plot.Right)
		y2 := y1
		if xN > x1 {
			y2 = y1 + (yN-y1)*(right-x1)/(xN-x1)
		}
		label := l.name + " " + displayNumber(ratString(l.line.At(in.n-1)), in.currency, displayPrice)
		v.Channel.Lines = append(v.Channel.Lines, chartChannel{X1: px(x1), Y1: px(y1), X2: px(right), Y2: px(y2), LabelY: px(y2 - 4), Kind: l.kind, Label: label})
		v.StatusRows = append(v.StatusRows, judged(l.name+" ("+dir+", "+channelRule+")", l.kind, l.line.At, l.high, ch.Last))
	}
}
