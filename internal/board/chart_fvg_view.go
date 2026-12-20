package board

import (
	"math/big"
	"time"
)

// jFVG carries display prices, drawing coordinates and the first time of
// each reached state. WidthPct is a fraction, with nil for a zero midpoint.
type jFVG struct {
	Practice   *practiceBoxPrices `json:"practice,omitempty"`
	Label      string             `json:"label,omitempty"`
	Rule       string             `json:"rule"`
	Bull       bool               `json:"bull"`
	T          int64              `json:"t"`
	ConfirmedT int64              `json:"confirmed_t"`
	ToT        int64              `json:"to_t"`
	FlipT      *int64             `json:"flip_t,omitempty"`
	Top        string             `json:"top"`
	Mid        string             `json:"mid"`
	Bottom     string             `json:"bottom"`
	Stop       string             `json:"stop"`
	T1         string             `json:"t1"`
	T1Y        float64            `json:"t1_y"`
	TopY       float64            `json:"top_y"`
	MidY       float64            `json:"mid_y"`
	BottomY    float64            `json:"bottom_y"`
	Wide       bool               `json:"wide,omitempty"`
	WidthPct   *float64           `json:"width_pct"`
	State      string             `json:"state"`
	First      map[string]int64   `json:"first"`
}

type chartFVGRow struct {
	Kind, Side, Confirmed, Top, Mid, Bottom, Width, Stop, State, T1 string
	History                                                         []chartFVGEvent
}

type chartFVGEvent struct {
	State, At string
}

const fvgListRows = 5

func addFairValueGaps(v *chartView, d *chartData, bars []fvgBar, pivots []obPivot) {
	show := func(r *big.Rat) string { return displayNumber(ratString(r), d.Currency, displayPrice) }
	gaps := fairValueGapsV1(bars, pivots)
	minimumWidth := big.NewRat(1, 1000)
	for _, g := range gaps {
		j := jFVG{
			Rule: fvgRule, Bull: g.Bull, T: g.From.Unix(), ConfirmedT: g.Confirmed.Unix(), ToT: d.LastT,
			Top: show(g.Top), Mid: show(g.Mid), Bottom: show(g.Bottom), Stop: show(g.Stop),
			TopY: ratFloat(g.Top), MidY: ratFloat(g.Mid), BottomY: ratFloat(g.Bottom),
			T1: show(g.T1), T1Y: ratFloat(g.T1),
			State: fvgStateKeys[g.State], First: make(map[string]int64),
		}
		if v.Practice != nil {
			j.Practice = boxPrices(g.Top, g.Bottom, g.Stop, g.T1)
		}
		if g.WidthPct != nil {
			width := ratFloat(g.WidthPct)
			j.WidthPct = &width
			j.Wide = v.FilterFVG() && g.WidthPct.Cmp(minimumWidth) >= 0
		}
		for state, at := range g.First {
			if !at.IsZero() {
				j.First[fvgStateKeys[state]] = at.Unix()
			}
		}
		if flip, ok := j.First["closed_through"]; ok {
			j.FlipT = &flip
		}
		if retest, ok := j.First["inverted_retest"]; ok {
			j.ToT = retest
		}
		d.FVG = append(d.FVG, j)
		d.fvgEdges = append(d.fvgEdges, zoneEdges{g.Top, g.Bottom})
	}
	for i := len(gaps) - 1; i >= max(0, len(gaps)-fvgListRows); i-- {
		v.FVGRows = append(v.FVGRows, fvgRow(gaps[i], d.FVG[i]))
	}
	if v.FilterFVG() {
		for i := len(gaps) - 1; i >= 0 && len(v.FVGWideRows) < fvgListRows; i-- {
			if d.FVG[i].Wide {
				v.FVGWideRows = append(v.FVGWideRows, fvgRow(gaps[i], d.FVG[i]))
			}
		}
	}
}

func fvgLabels(bull bool) [fvgStateCount]string {
	labels := [fvgStateCount]string{"미접촉", "상단 접촉", "중간 접촉", "하단 접촉", "종가 이탈", "손절 도달", "반대편 재접촉"}
	if !bull {
		labels[fvgTouchedTop], labels[fvgTouchedBottom] = labels[fvgTouchedBottom], labels[fvgTouchedTop]
	}
	return labels
}

func fvgRow(g fairValueGap, j jFVG) chartFVGRow {
	atKST := func(at time.Time) string { return at.In(kst).Format("01-02 15:04") + " KST" }
	labels := fvgLabels(g.Bull)
	side, kind := "상승", "bull"
	if !g.Bull {
		side, kind = "하락", "bear"
	}
	row := chartFVGRow{
		Kind: kind, Side: side, Confirmed: atKST(g.Confirmed),
		Top: j.Top, Mid: j.Mid, Bottom: j.Bottom, Stop: j.Stop, T1: j.T1, Width: "—", State: labels[g.State],
	}
	if g.WidthPct != nil {
		pct := new(big.Rat).Mul(g.WidthPct, big.NewRat(100, 1))
		row.Width = ratString(pct) + "%"
	}
	for state, at := range g.First {
		if !at.IsZero() {
			row.History = append(row.History, chartFVGEvent{labels[state], atKST(at)})
		}
	}
	return row
}
