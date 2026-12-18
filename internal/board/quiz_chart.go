package board

import (
	"context"
	"encoding/json"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"golang.org/x/sync/errgroup"
)

// WithQuizBars draws a chart on the quiz page (hk 9317) from the chart API, the
// stored-bar source chart_bars_until reads and quiz anchors are checked against.
func WithQuizBars(src chartapi.Source) Option {
	return func(s *server) { s.quizBars = src }
}

const (
	// quizWriterBars is the most bars one chart_bars_until call gives a writer.
	quizWriterBars  = 500
	quizContextBars = 20   // bars kept before the earliest anchor
	quizMinBars     = 60   // stored bars before the cutoff worth reading further back for
	quizMaxHistory  = 1500 // most bars up to the cutoff
	quizMaxAfter    = 1500 // most bars after the cutoff
)

// quizReadBudget bounds the bar reads of one page: past it the page is served
// with the bars that arrived, the newest first.
const quizReadBudget = 12 * time.Second

// quizChart is what the browser draws: the bar slots, and after the reveal the
// cutoff line, the numbered spots and the plan boxes.
type quizChart struct {
	TF     string     `json:"tf"`
	Bars   []jBar     `json:"bars"`
	Cutoff int64      `json:"cutoff_t,omitempty"`
	Spots  []quizSpot `json:"spots,omitempty"`
	Plans  []quizPlan `json:"plans,omitempty"`
	// history is the slots up to the cutoff, which the what-if panel reads.
	history []jBar
}

// SeedJSON is embedded as escaped HTML text, like the symbol chart's.
func (c quizChart) SeedJSON() (string, error) {
	body, err := json.Marshal(c)
	return string(body), err
}

// quizSpot is one evidence anchor on the chart. N is its number, in item order.
type quizSpot struct {
	N     int    `json:"n"`
	Item  int    `json:"item"`
	Shape string `json:"shape"` // zone, line or bar
	Kind  string `json:"kind,omitempty"`
	T     int64  `json:"t"` // the slot of the anchor's bar
	Price string `json:"price,omitempty"`
	High  string `json:"high,omitempty"`
}

// quizPlan is a plan item's position, drawn as boxes from From to the right end.
type quizPlan struct {
	Item     int    `json:"item"`
	From     int64  `json:"from_t"`
	Entry    string `json:"entry"`
	Stop     string `json:"stop"`
	TP1      string `json:"tp1"`
	TP2      string `json:"tp2,omitempty"`
	R        string `json:"r"`
	Decision string `json:"decision"`
}

// quizAnchors are the evidence anchors of one item.
func quizAnchors(evidence json.RawMessage) []predictions.QuizEvidenceAnchor {
	var v struct {
		Anchors []predictions.QuizEvidenceAnchor `json:"anchors"`
	}
	if json.Unmarshal(evidence, &v) != nil {
		return nil
	}
	return v.Anchors
}

// quizEarliestAnchor is the oldest bar the evidence or identify keys point at,
// zero when none. An unrevealed view holds neither, so it is always zero there.
func quizEarliestAnchor(items []predictions.QuizItemView) time.Time {
	var first time.Time
	see := func(at time.Time) {
		if !at.IsZero() && (first.IsZero() || at.Before(first)) {
			first = at
		}
	}
	for _, item := range items {
		for _, a := range quizAnchors(item.Evidence) {
			see(a.BarOpenAt)
		}
		if item.Kind == predictions.QuizIdentify {
			var key struct {
				Anchors []predictions.QuizAnchor `json:"anchors"`
			}
			if json.Unmarshal(item.AnswerKey, &key) == nil {
				for _, a := range key.Anchors {
					see(a.BarOpenAt)
				}
			}
		}
	}
	return first
}

// quizBaseHistory is how many bar slots up to the cutoff every chart of tf
// reads: all that a writer can have read with chart_bars_until at the cutoff,
// and context. It depends on nothing else, so an unrevealed page does not tell
// where an anchor is. A 12h writer reads 4h bars, three to a bar.
func quizBaseHistory(tf string) int {
	if tf == "12h" {
		return (quizWriterBars+2)/3 + quizContextBars
	}
	return quizWriterBars + quizContextBars
}

// quizHistory is the base history, reaching back further only for an anchor,
// which only a revealed view has.
func quizHistory(tf string, step time.Duration, end, earliest time.Time) int {
	n := quizBaseHistory(tf)
	if !earliest.IsZero() && earliest.Before(end) {
		n = max(n, int(end.Sub(earliest)/step)+quizContextBars)
	}
	return min(n, quizMaxHistory)
}

// readQuizSlots answers every bar slot of [from, end) from the chart API, and
// whether a read failed. A 12h bar is folded from its three 4h bars, as
// chart_bars_until's writers read them.
func readQuizSlots(ctx context.Context, src chartapi.Source, series chartapi.Series, step time.Duration, from, end time.Time) ([]jBar, bool) {
	sourceStep := step
	if step == 12*time.Hour {
		sourceStep = 4 * time.Hour
	}
	var (
		mu      sync.Mutex
		answers = map[time.Time]chartapi.Answer{}
		failed  bool
		group   errgroup.Group
	)
	group.SetLimit(4)
	// Newest first: what a slow read leaves out is the oldest history.
	for hi := end; hi.After(from); {
		lo := hi.Add(-chartapi.MaxSpan(sourceStep))
		if lo.Before(from) {
			lo = from
		}
		a, b := lo, hi
		group.Go(func() error {
			read, err := chartapi.Window(ctx, src, series, sourceStep, a, b)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed = true
				return nil
			}
			for open, answer := range read {
				answers[open] = answer
			}
			return nil
		})
		hi = lo
	}
	_ = group.Wait()
	slots := make([]jBar, 0, int(end.Sub(from)/step))
	for open := from; open.Before(end); open = open.Add(step) {
		slots = append(slots, foldQuizSlot(open, step, sourceStep, answers))
	}
	return slots, failed
}

// foldQuizSlot is the bar of [open, open+step). It is unknown when a part is
// missing, and "no_trade" when no part traded.
func foldQuizSlot(open time.Time, step, sourceStep time.Duration, answers map[time.Time]chartapi.Answer) jBar {
	out := jBar{T: open.Unix(), S: "unknown"}
	var high, low *big.Rat
	bar := jBar{T: open.Unix(), S: "ok"}
	for at := open; at.Before(open.Add(step)); at = at.Add(sourceStep) {
		answer, ok := answers[at]
		switch {
		case !ok || answer.Outcome == chartapi.Incomplete:
			return out
		case answer.Outcome == chartapi.NoTrade:
			continue
		}
		h, haveHigh := new(big.Rat).SetString(answer.Bar.High)
		l, haveLow := new(big.Rat).SetString(answer.Bar.Low)
		if !haveHigh || !haveLow {
			return out
		}
		if high == nil {
			bar.O = answer.Bar.Open
		}
		if high == nil || h.Cmp(high) > 0 {
			high, bar.H = h, answer.Bar.High
		}
		if low == nil || l.Cmp(low) < 0 {
			low, bar.L = l, answer.Bar.Low
		}
		bar.C = answer.Bar.Close
	}
	if high == nil {
		out.S = "no_trade"
		return out
	}
	return bar
}

func quizTraded(slots []jBar) int {
	n := 0
	for _, s := range slots {
		if s.S == "ok" {
			n++
		}
	}
	return n
}

// quizChartFor builds the chart of one question and the notes under it, from the
// question as the operator may see it. The chart is nil when there is no bar to
// draw.
func (s server) quizChartFor(ctx context.Context, view predictions.QuizView, now time.Time) (*quizChart, []string) {
	step, ok := predictions.QuizTimeframes[view.TF]
	sym, symErr := predictionscore.ParseSymbol(view.Symbol)
	if s.quizBars == nil {
		return nil, []string{"저장 봉 조회가 설정되지 않아 차트가 없습니다."}
	}
	series, routeErr := chartapi.Route(sym.Exchange, sym.Ticker)
	if !ok || symErr != nil || routeErr != nil {
		return nil, []string{"이 종목은 저장 봉이 없어 차트를 그릴 수 없습니다."}
	}
	ctx, cancel := context.WithTimeout(ctx, quizReadBudget)
	defer cancel()

	// Only bars closed by the cutoff are read before the reveal.
	cut := view.CutoffAt.UTC().Truncate(step)
	if t := now.UTC().Truncate(step); t.Before(cut) {
		cut = t
	}
	earliest := quizEarliestAnchor(view.Items)
	history := quizHistory(view.TF, step, cut, earliest)
	from := cut.Add(-time.Duration(history) * step)
	slots, failed := readQuizSlots(ctx, s.quizBars, series, step, from, cut)
	for more := 0; more < 3 && !failed && quizTraded(slots) < quizMinBars; more++ {
		earlier := from.Add(-time.Duration(quizBaseHistory(view.TF)) * step)
		older, olderFailed := readQuizSlots(ctx, s.quizBars, series, step, earlier, from)
		slots, from, failed = append(older, slots...), earlier, olderFailed
	}
	before := len(slots)

	var notes []string
	revealed := view.RevealedAt != nil
	if revealed {
		until := view.OutcomeUntil.UTC()
		if now.Before(until) {
			until = now.UTC()
		}
		until = until.Truncate(step)
		if limit := cut.Add(quizMaxAfter * step); until.After(limit) {
			until = limit
			notes = append(notes, "문제 시점 뒤 봉은 "+strconv.Itoa(quizMaxAfter)+"개까지만 표시합니다.")
		}
		if until.After(cut) {
			after, afterFailed := readQuizSlots(ctx, s.quizBars, series, step, cut, until)
			slots, failed = append(slots, after...), failed || afterFailed
		}
	}

	// Slots before the first stored bar are dropped. After the reveal the slot of
	// the earliest anchor is kept, so its spot has a place.
	first := slices.IndexFunc(slots, func(b jBar) bool { return b.S == "ok" })
	if first < 0 {
		if failed {
			return nil, []string{"저장 봉을 읽지 못해 차트가 없습니다. 잠시 뒤 다시 열어 주세요."}
		}
		return nil, []string{"이 구간의 저장 봉이 없어 차트가 없습니다."}
	}
	if revealed && !earliest.IsZero() {
		if at := earliest.UTC().Truncate(step).Unix(); at >= slots[0].T && at < slots[first].T {
			first = int((at - slots[0].T) / int64(step/time.Second))
		}
	}
	slots, before = slots[first:], max(before-first, 0)

	missing := 0
	for i := range slots {
		switch slots[i].S {
		case "unknown":
			missing++
		case "no_trade":
			slots[i].S = "unknown" // drawn as a gap, but not missing
		}
	}
	if missing > 0 {
		notes = append(notes, "저장 봉 "+strconv.Itoa(missing)+"개가 비어 있습니다.")
	}
	if failed {
		notes = append(notes, "일부 저장 봉을 읽지 못했습니다. 잠시 뒤 다시 열어 주세요.")
	}
	chart := &quizChart{TF: view.TF, Bars: slots, history: slots[:before]}
	if revealed {
		if len(slots) > before {
			chart.Cutoff = slots[before].T
		} else {
			notes = append(notes, "문제 시점 뒤 저장 봉이 아직 없습니다.")
		}
		chart.Spots = quizSpots(view.Items, step)
		chart.Plans = quizPlans(view.Items, slots, before)
	}
	return chart, notes
}

// quizSpots numbers every evidence anchor of every item, in item order.
func quizSpots(items []predictions.QuizItemView, step time.Duration) []quizSpot {
	var spots []quizSpot
	for _, item := range items {
		for _, a := range quizAnchors(item.Evidence) {
			spot := quizSpot{N: len(spots) + 1, Item: item.Seq, Shape: "bar", Kind: a.Kind,
				T: a.BarOpenAt.UTC().Truncate(step).Unix(), Price: a.Price}
			switch a.Kind {
			case "zone":
				spot.Shape, spot.High = "zone", a.PriceHigh
			case "level", "entry", "stop", "target":
				spot.Shape = "line"
			}
			spots = append(spots, spot)
		}
	}
	return spots
}

// quizPlanKey is the plan key the page shows.
type quizPlanKey struct {
	Entry    string `json:"entry"`
	Stop     string `json:"stop"`
	TP1      string `json:"tp1"`
	TP2      string `json:"tp2"`
	R        string `json:"r"`
	Decision string `json:"decision"`
}

// reward is the key's stated r, else |tp1-entry|/|entry-stop|.
func (k quizPlanKey) reward() string {
	if k.R != "" {
		return k.R
	}
	entry, ok1 := new(big.Rat).SetString(k.Entry)
	stop, ok2 := new(big.Rat).SetString(k.Stop)
	tp1, ok3 := new(big.Rat).SetString(k.TP1)
	if !ok1 || !ok2 || !ok3 || entry.Cmp(stop) == 0 {
		return ""
	}
	r := new(big.Rat).Quo(new(big.Rat).Sub(tp1, entry), new(big.Rat).Sub(entry, stop))
	return strings.TrimSuffix(strings.TrimRight(r.Abs(r).FloatString(2), "0"), ".")
}

// quizPlanMinWidth is the fewest slots a plan box spans, so it can be seen when
// few bars follow the cutoff.
const quizPlanMinWidth = 12

func quizPlans(items []predictions.QuizItemView, slots []jBar, before int) []quizPlan {
	var plans []quizPlan
	for _, item := range items {
		var k quizPlanKey
		if item.Kind != predictions.QuizPlan || json.Unmarshal(item.AnswerKey, &k) != nil {
			continue
		}
		from := max(min(before, len(slots)-quizPlanMinWidth), 0)
		plans = append(plans, quizPlan{Item: item.Seq, From: slots[from].T,
			Entry: k.Entry, Stop: k.Stop, TP1: k.TP1, TP2: k.TP2, R: k.reward(), Decision: quizDecisionText[k.Decision]})
	}
	return plans
}
