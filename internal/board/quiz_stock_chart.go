package board

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// Only the page serves stock charts. Layers and prefill still require a chart API route.
func quizStockDaily(view predictions.QuizView) bool {
	return view.TF == "1d" && predictions.IsQuizStock(view.Symbol)
}

// A board with only a chart API has no stored stock reader. A standalone
// source (including a fixture) implements the stored read directly.
func (s server) quizStockReader() func(context.Context, chartseries.Request) (chartseries.Result, error) {
	if s.chart == nil {
		return nil
	}
	stored, direct := historyChartReaders(s.chart)
	switch s.chart.(type) {
	case chartseries.Readers, *chartseries.Readers:
		return stored
	}
	if stored != nil {
		return stored
	}
	return direct
}

func (s server) quizStockChart(ctx context.Context, view predictions.QuizView, now time.Time) quizChartReply {
	reply := quizChartReply{Revealed: view.RevealedAt != nil, Notes: []string{}}
	read := s.quizStockReader()
	if read == nil {
		reply.Notes = []string{quizChartNoSource}
		return reply
	}
	exchange, ticker, _ := strings.Cut(view.Symbol, ":")
	market, venue := chartseries.StockRoute(exchange)
	cut := view.CutoffAt.UTC()
	until := cut
	var earliest time.Time
	if reply.Revealed {
		earliest = quizEarliestAnchor(view.Items)
		until = view.OutcomeUntil.UTC()
		if now.Before(until) {
			until = now.UTC()
		}
	}
	for _, item := range view.Items {
		if f := item.Focus; f != nil && (earliest.IsZero() || f.From.Before(earliest)) {
			earliest = f.From
		}
	}

	// Page forward through bounded calendar windows so the outcome cap keeps
	// the first bars after the cutoff. A session can close across a page edge.
	q := chartseries.Request{Market: market, Symbol: ticker, TF: view.TF, From: cut.AddDate(0, 0, -quizMaxHistory), AsOf: until}
	var slots []jBar
	before := 0
	for q.From.Before(until) && len(slots)-before < quizMaxAfter {
		q.Until = q.From.AddDate(3, 0, 0)
		if until.Before(q.Until) {
			q.Until = until
		}
		bars, _, err := chartseries.StoredBarsUntil(ctx, read, q, venue, quizMaxHistory+quizMaxAfter)
		if err != nil {
			reply.Notes = []string{quizChartUnread}
			return reply
		}
		for _, b := range bars {
			if !b.End.After(cut) {
				before++
			} else if len(slots)-before == quizMaxAfter {
				break
			}
			slots = append(slots, jBar{T: b.At.Unix(), S: "ok", O: b.Open, H: b.High, L: b.Low, C: b.Close})
		}
		q.From = q.Until
	}
	if len(slots) == 0 {
		reply.Notes = []string{quizChartEmpty}
		return reply
	}

	// Context is counted in stored bars, including across holidays and gaps.
	const stockHistory = 120
	first := max(0, before-stockHistory)
	if !earliest.IsZero() {
		i := slices.IndexFunc(slots[:before], func(b jBar) bool { return b.T >= earliest.Unix() })
		if i >= 0 {
			first = min(first, max(0, i-quizContextBars))
		}
	}
	slots = slots[first:]
	before -= first
	chart := &quizChart{TF: view.TF, Market: market, Bars: slots}
	for _, item := range view.Items {
		out := quizChartItem{Seq: item.Seq}
		if f := item.Focus; f != nil {
			for _, b := range slots {
				at := time.Unix(b.T, 0)
				if at.Before(f.From) || !at.Before(f.Until) {
					continue
				}
				if out.Focus == nil {
					out.Focus = &quizChartFocus{First: b.T, Prices: f.ReferencePrices}
				}
				out.Focus.Last = b.T
			}
		}
		chart.Items = append(chart.Items, out)
	}
	return finishQuizChart(view, reply, chart, before, 0, nil)
}
