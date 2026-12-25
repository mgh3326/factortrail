package board

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// The structure layers of one quiz question (hk 10043): four short lists the
// page draws over its chart, taken from what ChartAnnotations draws on the
// board's own window at the question's cutoff; of the false breakouts only the
// newest bar's are detected (hk 10761). Only the question's symbol, timeframe
// and cutoff are used, and no bar at or after the cutoff is read, so the answer
// is the same before and after the reveal and holds nothing of the answers.

// Why a reply holds no layer. An empty reason with empty lists means the bars
// were read and there is nothing to draw.
const (
	quizLayersUnsupported = "unsupported"  // 12h, or no stored bars of the symbol
	quizLayersMissing     = "missing_bars" // a bar of the window is not stored
	quizLayersUnread      = "unread"       // a bar of the window was not read
	quizLayersNoBars      = "no_bars"      // the window holds no bar
)

// How many items a list holds at most.
const (
	quizLayerPivots    = 2 // highs, and the same of lows
	quizLayerNecklines = 2
	quizLayerBlocks    = 3
)

// quizLevelLayer is one horizontal price with the open of the bar it names.
type quizLevelLayer struct {
	Label string `json:"label"`
	Price string `json:"price"`
	T     int64  `json:"t"`
}

type quizBlockLayer struct {
	Label  string `json:"label"`
	Side   string `json:"side"` // bull | bear
	Top    string `json:"top"`
	Bottom string `json:"bottom"`
	T      int64  `json:"t"`
}

// quizConfirmLayer has no time, side or structure name on purpose: the line
// must not name the bar a question may ask for.
type quizConfirmLayer struct {
	Label string `json:"label"`
	Price string `json:"price"`
}

// quizLayers are the four lists, each newest first and never null.
type quizLayers struct {
	Structure []quizLevelLayer   `json:"structure"`
	Neckline  []quizLevelLayer   `json:"neckline"`
	OB        []quizBlockLayer   `json:"ob"`
	Confirm   []quizConfirmLayer `json:"confirm"`
}

// quizLayersReply answers GET /quiz/{id}/layers.
type quizLayersReply struct {
	Layers quizLayers `json:"layers"`
	Reason string     `json:"reason"`
}

func (s server) quizLayersData(w http.ResponseWriter, r *http.Request) {
	detail, ok := s.quizQuestion(w, r)
	if !ok || !quizStateNamed(w, r, detail.RevealedAt != nil) {
		return
	}
	q := detail.Question
	reply := s.quizLayersFor(r.Context(), q.Symbol, q.TF, q.CutoffAt, nowFunc())
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(reply)
}

// quizLayersFor takes only what names the question's bars, so nothing else of
// the question can reach the reply.
func (s server) quizLayersFor(ctx context.Context, symbol, tf string, cutoffAt, now time.Time) quizLayersReply {
	without := func(reason string) quizLayersReply {
		return quizLayersReply{Layers: emptyQuizLayers(), Reason: reason}
	}
	r, ok := QuizChartRangeFor(predictions.QuizView{Symbol: symbol, TF: tf, CutoffAt: cutoffAt}, now)
	// The board's chart has 12h bars, but the quiz folds them from 4h ones.
	if !ok || tf == "12h" || s.quizBars == nil {
		return without(quizLayersUnsupported)
	}
	sym, err := predictionscore.ParseSymbol(symbol)
	if err != nil {
		return without(quizLayersUnsupported)
	}
	readCtx, cancel := context.WithTimeout(ctx, quizReadBudget)
	defer cancel()
	market := r.Series.Venue
	bars, reason := readQuizLayerBars(readCtx, quizStored{s.quizBars}, r.Series, tf, r.step, r.Cutoff)
	if reason != "" {
		return without(reason)
	}
	found, d, in := drawnAnnotations(market, sym.Ticker, tf, r.Cutoff, bars)
	// The request's context: the read budget is no limit on the walk.
	found.FalseBreakouts = annotationFalseBreakouts(newestFakeouts(ctx, d, in))
	return quizLayersReply{Layers: quizLayersOf(found, bars)}
}

// quizSlotFrom is the first slot of step that opens at or after t.
func quizSlotFrom(t time.Time, step time.Duration) time.Time {
	at := t.UTC().Truncate(step)
	if at.Before(t) {
		at = at.Add(step)
	}
	return at
}

// quizLayerRange is the first slot of the board's window of one market ending
// at cutoff, and the first slot of the margin before it.
func quizLayerRange(market, tf string, step time.Duration, cutoff time.Time) (margin, window time.Time) {
	from := AnnotationFrom(market, tf, cutoff)
	if from.IsZero() { // a window of a bar count
		_, count := AnnotationWindow(market, tf, cutoff)
		from = cutoff.Add(-time.Duration(count) * step)
	}
	return quizSlotFrom(from.Add(-ChartMargin(market, tf)), step), quizSlotFrom(from, step)
}

// readQuizLayerBars reads the bars ChartAnnotations takes, oldest first, or the
// reason there is no layer. Slots before the first confirmed bar are a new
// listing and are dropped. After it, a bar of the window that is not stored
// refuses, and one of the margin is only left out. A bar of the window that was
// not read refuses wherever it is, since it proves no new listing: a read that
// failed, or a direct read's incomplete bar when its fill failed.
func readQuizLayerBars(ctx context.Context, src chartapi.Source, series chartapi.Series, tf string, step time.Duration, cutoff time.Time) ([]chartseries.Bar, string) {
	market := series.Venue
	from, window := quizLayerRange(market, tf, step, cutoff)
	var judge quizJudge
	if _, direct := chartapi.Direct(series, step); direct {
		judge = quizUnfilled
	}
	answers, read := readQuizAnswers(ctx, src, series, step, from, cutoff, judge)
	if read.unsupported {
		return nil, quizLayersUnsupported
	}
	// Only Upbit sends no candle for a slot without a trade (chartBucketBars).
	flagged := market == "upbit" && step < 24*time.Hour
	var (
		bars                      []chartseries.Bar
		unread, missing, inWindow bool
		// What lies between the last bar and the next one.
		noTrade, unknown bool
	)
	for open := from; open.Before(cutoff); open = open.Add(step) {
		held := !open.Before(window)
		answer, ok := answers[open]
		switch {
		case answer.Err != nil:
			unread, unknown = unread || held, true
		case ok && answer.Outcome == chartapi.Confirmed:
			b := answer.Bar
			bars = append(bars, chartseries.Bar{
				Row: chartseries.Row{At: open, Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume},
				End: open.Add(step), Complete: true,
				NoTradeGap: flagged && len(bars) > 0 && noTrade && !unknown,
			})
			inWindow = inWindow || held
			noTrade, unknown = false, false
		case ok && answer.Outcome == chartapi.NoTrade:
			noTrade = true
		default:
			missing = missing || held && len(bars) > 0
			unknown = true
		}
	}
	switch {
	case unread:
		return nil, quizLayersUnread
	case missing:
		return nil, quizLayersMissing
	case !inWindow:
		return nil, quizLayersNoBars
	}
	return bars, ""
}

// quizUnfilled marks the incomplete bars of a direct read whose fill failed as
// not read: nothing stores those bars, so the API answers a failed fetch of
// them as incomplete.
func quizUnfilled(read map[time.Time]chartapi.Answer, report chartapi.FillReport) {
	err := chartapi.DirectFillError(read, report)
	if err == nil {
		return
	}
	for open, answer := range read {
		if answer.Outcome == chartapi.Incomplete {
			answer.Err = err
			read[open] = answer
		}
	}
}

func emptyQuizLayers() quizLayers {
	return quizLayers{Structure: []quizLevelLayer{}, Neckline: []quizLevelLayer{}, OB: []quizBlockLayer{}, Confirm: []quizConfirmLayer{}}
}

// quizLayersOf picks the four lists out of what the chart draws on bars.
func quizLayersOf(found Annotations, bars []chartseries.Bar) quizLayers {
	out := emptyQuizLayers()
	newest := func(a, b quizLevelLayer) int { return cmp.Compare(b.T, a.T) }

	highs, lows := 0, 0
	for _, p := range found.Pivots {
		if p.Scale != "major" || p.ClosedBeyond {
			continue
		}
		n, label := &highs, "고점"
		if p.Kind == "low" {
			n, label = &lows, "저점"
		}
		if *n == quizLayerPivots {
			continue
		}
		if *n == 0 {
			label = "직전 " + label
		}
		*n++
		out.Structure = append(out.Structure, quizLevelLayer{Label: label, Price: p.Price, T: p.BarTime.UTC.Unix()})
	}

	// The chart lists patterns by their anchors; this list is by the bar that
	// formed each one.
	for _, p := range found.Patterns {
		if p.Neckline == "" || p.Rejected != "" || p.FormedAt == nil {
			continue
		}
		// FormedAt is the close that formed it; the bar is the last one open
		// before that instant.
		i, _ := slices.BinarySearchFunc(bars, p.FormedAt.UTC, func(b chartseries.Bar, at time.Time) int { return b.At.Compare(at) })
		if i == 0 {
			continue
		}
		out.Neckline = append(out.Neckline, quizLevelLayer{Label: "넥라인", Price: p.Neckline, T: bars[i-1].At.Unix()})
	}
	slices.SortStableFunc(out.Neckline, newest)
	out.Neckline = out.Neckline[:min(len(out.Neckline), quizLayerNecklines)]

	for _, ob := range found.OrderBlocks {
		if ob.EndBarTime == nil && len(out.OB) < quizLayerBlocks {
			out.OB = append(out.OB, quizBlockLayer{Label: "오더 블록", Side: ob.Side, Top: ob.Top, Bottom: ob.Bottom, T: ob.BarTime.UTC.Unix()})
		}
	}

	if len(found.FalseBreakouts) > 0 {
		last := found.FalseBreakouts[0]
		i := slices.IndexFunc(bars, func(b chartseries.Bar) bool { return b.At.Equal(last.BarTime.UTC) })
		if i >= 0 {
			text := bars[i].High
			if last.Direction == "bear" {
				text = bars[i].Low
			}
			if price, ok := exactPrice(text); ok {
				out.Confirm = append(out.Confirm, quizConfirmLayer{Label: "확인선", Price: exactDecimal(price)})
			}
		}
	}
	return out
}
