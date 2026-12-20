package board

import (
	"context"
	"net/url"
	"slices"
	"time"
)

type practiceHTF struct {
	Choices  []string
	TF       string
	On       bool
	Selected bool
}

func practiceHigherTimeframe(market, tf string, q url.Values) practiceHTF {
	var h practiceHTF
	step := chartMarketStep(market, tf)
	for _, candidate := range chartTimeframes {
		if chartMarketStep(market, candidate.TF) > step {
			h.Choices = append(h.Choices, candidate.TF)
		}
	}
	if len(h.Choices) == 0 {
		return h
	}
	h.TF = h.Choices[0]
	if slices.Contains(h.Choices, "4h") {
		h.TF = "4h"
	}
	if selected := q.Get("htf"); slices.Contains(h.Choices, selected) {
		h.TF = selected
		h.Selected = true
	}
	h.On = q.Get("htf_boxes") == "1"
	return h
}

func (h practiceHTF) carry(link string) string {
	if h.Selected || h.On {
		link += "&htf=" + h.TF
	}
	if h.On {
		link += "&htf_boxes=1"
	}
	return link
}

type practiceHTFBoxes struct {
	TF  string `json:"tf"`
	End int64  `json:"end"`
	OB  []jOB  `json:"ob,omitempty"`
	FVG []jFVG `json:"fvg,omitempty"`
}

func (s server) addPracticeHTF(ctx context.Context, v *chartView, cutoff time.Time) {
	h := v.Practice.HTF
	if !h.On || v.Data == nil {
		return
	}
	higher := chartView{Market: v.Market, Symbol: v.Symbol, TF: h.TF, Practice: &practiceView{}}
	// Use the practice chart's source and window for this timeframe, as of
	// the lower candle's close. practiceInputUntil also rejects bars whose
	// actual close exceeds cutoff, even when a reader returns them.
	in := s.practiceInputUntil(ctx, &higher, cutoff, cutoff)
	if len(in.bars) == 0 {
		return
	}
	buildPracticeChart(&higher, in, len(in.bars)-1)
	if higher.Data == nil {
		return
	}
	d := v.Data
	boxes := &practiceHTFBoxes{TF: h.TF, End: cutoff.Unix()}
	clip := func(formed, end int64) (int64, int64, bool) {
		if end == 0 {
			end = boxes.End
		}
		left, right := max(formed, d.FirstT), min(end, boxes.End)
		return left, right, left <= right && right > d.FirstT
	}
	for _, box := range higher.Data.OB {
		if left, right, ok := clip(box.FormedT, box.EndT); ok {
			box.T, box.ToT = left, right
			box.Practice = nil
			boxes.OB = append(boxes.OB, box)
		}
	}
	for _, box := range higher.Data.FVG {
		if left, right, ok := clip(box.ConfirmedT, box.First["inverted_retest"]); ok {
			box.T, box.ToT = left, right
			if box.FlipT != nil {
				flip := min(max(*box.FlipT, left), right)
				box.FlipT = &flip
			}
			box.Practice = nil
			box.Label = fvgLabels(box.Bull)[slices.Index(fvgStateKeys[:], box.State)]
			boxes.FVG = append(boxes.FVG, box)
		}
	}
	d.HTF = boxes
}
