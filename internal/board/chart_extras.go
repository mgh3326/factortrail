package board

import (
	"context"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/positionsim"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// chartWait bounds how long a chart read waits for what is drawn beside its
// bars (hk 9184). A zero bound waits for the read to finish.
type chartWait struct {
	// bars bounds the wait for the chart API before stored bars are drawn.
	bars time.Duration
	// predictions bounds reading and scoring the predictions, which only fill
	// a table and marks. Reads that decide which controls the panel has (lines,
	// plans, the position list) are waited for. positions bounds the replay of the virtual positions, which goes on behind.
	predictions, positions time.Duration
	// plans reads the calculator's plans beside the bars.
	plans bool
}

// chartPaintWait is the bound of the panel's first paint.
var chartPaintWait = chartWait{bars: 1500 * time.Millisecond, predictions: 2 * time.Second, positions: time.Second, plans: true}

func within(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	if bound <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, bound)
}

// chartExtras are the reads of one chart that do not need its bars. Each
// writes into its own view, merged once all are done.
type chartExtras struct {
	group  sync.WaitGroup
	cancel context.CancelFunc

	predictions, drawn, held chartView
	rows                     []predictions.Row
	lines                    []predictions.LineRow
	positions                []positionsim.Result
	plans                    []planOption
	plansRead                bool
	holdingLines             []chartHoldingLine
}

func (e *chartExtras) run(read func()) {
	e.group.Add(1)
	go func() {
		defer e.group.Done()
		read()
	}()
}

// close waits for the reads of a chart that returned early.
func (e *chartExtras) close() {
	e.group.Wait()
	e.cancel()
}

func (s server) startChartExtras(ctx context.Context, market, symbol, tf string, now time.Time, wait chartWait) *chartExtras {
	bounded, cancel := within(ctx, wait.predictions)
	e := &chartExtras{cancel: cancel}
	e.predictions = chartView{Market: market, Symbol: symbol, TF: tf}
	e.drawn, e.held = e.predictions, e.predictions
	owner := ""
	if identity, ok := auth.IdentityFrom(ctx); ok {
		owner = auth.PrincipalKey(identity.Email)
	}
	e.run(func() { e.rows = s.listPredictions(bounded, &e.predictions, market, symbol) })
	if chartStep(tf) != 0 {
		e.run(func() { e.lines = s.activeLines(ctx, &e.drawn, market, symbol, tf) })
	}
	e.run(func() { e.positions = s.loadPositions(ctx, &e.held, market, symbol, owner, now, wait) })
	if market == "kr" && s.holdings != nil {
		e.run(func() { e.holdingLines = s.holdingLines(ctx, symbol, now) })
	}
	if sym := positionSymbol(market, symbol); wait.plans && s.plans != nil && sym != "" {
		e.plansRead = true
		e.run(func() { e.plans = s.planOptions(ctx, sym, lineCurrency(sym)) })
	}
	return e
}

// addTo puts the line and position panels on the view and returns the replays.
func (e *chartExtras) addTo(v *chartView) []positionsim.Result {
	v.Notes = append(append(v.Notes, e.drawn.Notes...), e.held.Notes...)
	v.LineSym, v.CanDraw, v.Lines, v.ReplayLines = e.drawn.LineSym, e.drawn.CanDraw, e.drawn.Lines, e.drawn.ReplayLines
	v.PosOn, v.PosSym, v.PosHide = e.held.PosOn, e.held.PosSym, e.held.PosHide
	v.Positions, v.PosPending = e.held.Positions, e.held.PosPending
	v.plans, v.plansRead = e.plans, e.plansRead
	return e.positions
}
