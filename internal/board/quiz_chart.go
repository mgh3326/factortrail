package board

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"regexp"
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
	quizContextBars = 20                             // bars kept before the earliest anchor
	quizMinBars     = 60                             // stored bars before the cutoff worth reading further back for
	quizMaxHistory  = predictions.MaxQuizHistoryBars // most bars up to the cutoff
	quizMaxAfter    = 1500                           // most bars after the cutoff
)

// quizReadBudget bounds the bar reads of one chart answer: past it the answer
// holds the bars that arrived, the newest first.
const quizReadBudget = 12 * time.Second

const (
	quizChartNoSource = "저장 봉 조회가 설정되지 않아 차트가 없습니다."
	quizChartUnread   = "저장 봉을 읽지 못해 차트가 없습니다. 잠시 뒤 다시 열어 주세요."
	quizChartEmpty    = "이 구간의 저장 봉이 없어 차트가 없습니다."
	quizChartUnserved = "이 종목은 저장 봉이 없어 차트를 그릴 수 없습니다."
)

// quizChart is what the browser draws: the bar slots, and after the reveal the
// cutoff line, the numbered spots and the plan prices.
type quizChart struct {
	TF     string          `json:"tf"`
	Market string          `json:"market,omitempty"`
	Bars   []jBar          `json:"bars"`
	Cutoff int64           `json:"cutoff_t,omitempty"`
	Spots  []quizSpot      `json:"spots,omitempty"`
	Plans  []quizPlan      `json:"plans,omitempty"`
	Items  []quizChartItem `json:"items,omitempty"`
	Mine   []quizPlan      `json:"mine,omitempty"`
}

// quizChartReply answers GET /quiz/{id}/chart. Chart is null when there is no
// bar to draw, and Notes then says why.
type quizChartReply struct {
	Revealed bool       `json:"revealed"`
	Chart    *quizChart `json:"chart"`
	Notes    []string   `json:"notes"`
	Solvable *bool      `json:"solvable,omitempty"`
	HasZone  bool       `json:"has_zone"`
	// Missing: some slot this answer wanted is unread or unknown, so a fill
	// could still supply it. MissingBars counts those slots.
	Missing     bool `json:"missing"`
	MissingBars int  `json:"missing_bars"`
	// Wait and Gained say what a fill came to, and are false for a stored read:
	// asking again later can still help, and new bars were stored.
	Wait   bool `json:"wait"`
	Gained bool `json:"gained"`
}

// quizStored asks for stored bars only, so no read waits for a fill. A direct
// read is asked as it is: no such bar is stored, and the API refuses a long
// one of stored bars only.
type quizStored struct{ chartapi.Source }

func (s quizStored) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	q.NoFill = !q.Interval.Direct()
	return s.Source.Bars(ctx, q)
}

// quizRead is what the reads of one chart came to besides its bars.
type quizRead struct {
	failed      bool // a read was not answered
	unsupported bool // the chart API does not serve the series
	again       bool // a fill was cut short or goes on
	gained      bool // a fill stored new bars
}

func (r quizRead) and(o quizRead) quizRead {
	return quizRead{r.failed || o.failed, r.unsupported || o.unsupported, r.again || o.again, r.gained || o.gained}
}

func quizReadOf(report chartapi.FillReport, err error) quizRead {
	out := quizRead{failed: err != nil, unsupported: errors.Is(err, chartapi.ErrUnsupported),
		again: report.Continuing, gained: report.Inserted > 0}
	switch report.State {
	case chartapi.FillTimeout, chartapi.FillPartial, chartapi.FillRateLimited, chartapi.FillBusy,
		chartapi.FillErrorState, chartapi.FillUnavailable:
		out.again = true
	}
	return out
}

type quizChartItem struct {
	Seq   int             `json:"seq"`
	Focus *quizChartFocus `json:"focus,omitempty"`
}

type quizChartFocus struct {
	First  int64    `json:"first"`
	Last   int64    `json:"last"`
	Prices []string `json:"prices,omitempty"`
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
// zero when none. Only called for a revealed question.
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
// and context. Beyond that, an unrevealed page can extend only for public focus. A 12h writer reads 4h bars, three to a bar.
func quizBaseHistory(tf string) int {
	if tf == "12h" {
		return (quizWriterBars+2)/3 + quizContextBars
	}
	return quizWriterBars + quizContextBars
}

// quizHistory extends the base history for a public focus or revealed anchor.
func quizHistory(tf string, step time.Duration, end, earliest time.Time) int {
	n := quizBaseHistory(tf)
	if !earliest.IsZero() && earliest.Before(end) {
		n = max(n, int(end.Sub(earliest)/step)+quizContextBars)
	}
	return min(n, quizMaxHistory)
}

// quizSourceStep is the timeframe the chart API reads for one quiz slot.
func quizSourceStep(step time.Duration) time.Duration {
	for tf, length := range predictions.QuizTimeframes {
		if length == step {
			_, source := predictions.QuizSource(tf)
			return source
		}
	}
	return step
}

// readQuizSlots answers every bar slot of [from, end) from the chart API, and
// says what the reads came to. A 12h bar is folded from its three 4h bars, as
// chart_bars_until's writers read them.
func readQuizSlots(ctx context.Context, src chartapi.Source, series chartapi.Series, step time.Duration, from, end time.Time) ([]jBar, quizRead) {
	sourceStep := quizSourceStep(step)
	answers, out := readQuizAnswers(ctx, src, series, sourceStep, from, end, nil)
	slots := make([]jBar, 0, int(end.Sub(from)/step))
	for open := from; open.Before(end); open = open.Add(step) {
		slots = append(slots, foldQuizSlot(open, step, sourceStep, answers))
	}
	return slots, out
}

// quizJudge may change the answers of one answered read by its fill report.
type quizJudge func(map[time.Time]chartapi.Answer, chartapi.FillReport)

// readQuizAnswers reads the sourceStep bars of [from, end), split by
// chartapi.MaxSpan, and answers them by their opens. A bar of a failed read
// carries the read's error. judge, when not nil, sees each answered read.
func readQuizAnswers(ctx context.Context, src chartapi.Source, series chartapi.Series, sourceStep time.Duration, from, end time.Time, judge quizJudge) (map[time.Time]chartapi.Answer, quizRead) {
	var (
		mu      sync.Mutex
		answers = map[time.Time]chartapi.Answer{}
		out     quizRead
		group   errgroup.Group
	)
	group.SetLimit(4)
	span := chartapi.MaxSpan(series, sourceStep)
	if span <= 0 { // no such bar is read, and the walk below would not move
		for open := from; sourceStep > 0 && open.Before(end); open = open.Add(sourceStep) {
			answers[open] = chartapi.Answer{Err: chartapi.ErrInvalid}
		}
		return answers, quizReadOf(chartapi.FillReport{}, chartapi.ErrInvalid)
	}
	// Newest first: what a slow read leaves out is the oldest history.
	for hi := end; hi.After(from); {
		lo := hi.Add(-span)
		if lo.Before(from) {
			lo = from
		}
		a, b := lo, hi
		group.Go(func() error {
			read, report, err := chartapi.WindowFill(ctx, src, series, sourceStep, a, b)
			mu.Lock()
			defer mu.Unlock()
			out = out.and(quizReadOf(report, err))
			if err != nil {
				for open := a; open.Before(b); open = open.Add(sourceStep) {
					answers[open] = chartapi.Answer{Err: err}
				}
				return nil
			}
			if judge != nil {
				judge(read, report)
			}
			for open, answer := range read {
				answers[open] = answer
			}
			return nil
		})
		hi = lo
	}
	_ = group.Wait()
	return answers, out
}

// foldQuizSlot is the bar of [open, open+step) by chartapi.Fold: unknown when
// a part is missing, "unread" when the request failed, and "no_trade" when no
// part traded.
func foldQuizSlot(open time.Time, step, sourceStep time.Duration, answers map[time.Time]chartapi.Answer) jBar {
	out := jBar{T: open.Unix(), S: "unknown"}
	switch answer := chartapi.Fold(open, step, sourceStep, answers); {
	case answer.Err != nil:
		out.S = "unread"
	case answer.Outcome == chartapi.NoTrade:
		out.S = "no_trade"
	case answer.Outcome == chartapi.Confirmed:
		b := answer.Bar
		out.S, out.O, out.H, out.L, out.C = "ok", b.Open, b.High, b.Low, b.Close
	}
	return out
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

// QuizChartRange describes the page's initial history and optional outcome reads.
// The history is [From, Cutoff) and the outcome is [Cutoff, Until) when Until
// is later. Extra reads for sparse history are decided by the page.
type QuizChartRange struct {
	Series              chartapi.Series
	From, Cutoff, Until time.Time
	SourceStep          time.Duration

	step        time.Duration
	earliest    time.Time
	afterCapped bool
}

// quizChartRoute checks whether a chart can be served without reading bars.
func quizChartRoute(view predictions.QuizView) (chartapi.Series, time.Duration, bool) {
	step, ok := predictions.QuizTimeframes[view.TF]
	sym, symErr := predictionscore.ParseSymbol(view.Symbol)
	series, routeErr := chartapi.Route(sym.Exchange, sym.Ticker)
	return series, step, ok && symErr == nil && routeErr == nil
}

func QuizChartRangeFor(view predictions.QuizView, now time.Time) (QuizChartRange, bool) {
	series, step, ok := quizChartRoute(view)
	if !ok {
		return QuizChartRange{}, false
	}

	// Only bars closed by the cutoff are read before the reveal.
	cut := view.CutoffAt.UTC().Truncate(step)
	if t := now.UTC().Truncate(step); t.Before(cut) {
		cut = t
	}
	r := QuizChartRange{Series: series, Cutoff: cut, Until: cut, SourceStep: quizSourceStep(step), step: step}
	if view.RevealedAt != nil {
		r.earliest = quizEarliestAnchor(view.Items)
	}
	var earliestFocus time.Time
	for _, item := range view.Items {
		if f := item.Focus; f != nil {
			first := f.From.Truncate(step)
			if earliestFocus.IsZero() || first.Before(earliestFocus) {
				earliestFocus = first
			}
		}
	}
	if !earliestFocus.IsZero() && (r.earliest.IsZero() || earliestFocus.Before(r.earliest)) {
		r.earliest = earliestFocus
	}
	history := quizHistory(view.TF, step, cut, r.earliest)
	r.From = cut.Add(-time.Duration(history) * step)
	if view.RevealedAt != nil {
		until := view.OutcomeUntil.UTC()
		if now.Before(until) {
			until = now.UTC()
		}
		until = until.Truncate(step)
		if limit := cut.Add(quizMaxAfter * step); until.After(limit) {
			until = limit
			r.afterCapped = true
		}
		if until.After(cut) {
			r.Until = until
		}
	}
	return r, true
}

// quizChartFor builds the chart of one question and the notes under it, from the
// question as the operator may see it. The chart is nil when there is no bar to
// draw. Without fill only stored bars are read.
func (s server) quizChartFor(ctx context.Context, view predictions.QuizView, now time.Time, fill bool) quizChartReply {
	reply := quizChartReply{Revealed: view.RevealedAt != nil, Notes: []string{}}
	without := func(note string) quizChartReply {
		reply.Notes = []string{note}
		return reply
	}
	ctx, cancel := context.WithTimeout(ctx, quizReadBudget)
	defer cancel()
	if quizStockDaily(view) {
		return s.quizStockChart(ctx, view, now)
	}
	if s.quizBars == nil {
		return without(quizChartNoSource)
	}
	r, ok := QuizChartRangeFor(view, now)
	if !ok {
		return without(quizChartUnserved)
	}
	src := s.quizBars
	if !fill {
		src = quizStored{src}
	}

	step, cut, from, earliest := r.step, r.Cutoff, r.From, r.earliest
	items := make([]quizChartItem, 0, len(view.Items))
	for _, item := range view.Items {
		out := quizChartItem{Seq: item.Seq}
		if f := item.Focus; f != nil {
			out.Focus = &quizChartFocus{First: f.From.Truncate(step).Unix(),
				Last: f.Until.Add(-time.Nanosecond).Truncate(step).Unix(), Prices: f.ReferencePrices}
		}
		items = append(items, out)
	}
	zones := quizQuestionZones(view.Prompt, items, cut, step)
	reply.HasZone = len(zones) > 0

	// Start with the revealed outcome and leave at least half the remaining
	// page budget for history, even if the outcome provider stalls.
	var after []jBar
	var afterRead quizRead
	if r.Until.After(cut) {
		deadline, _ := ctx.Deadline()
		outcomeCtx, cancelOutcome := context.WithTimeout(ctx, time.Until(deadline)/2)
		after, afterRead = readQuizSlots(outcomeCtx, src, r.Series, step, cut, r.Until)
		cancelOutcome()
	}
	slots, read := readQuizSlots(ctx, src, r.Series, step, from, cut)
	historyLimit := cut.Add(-quizMaxHistory * step)
	for more := 0; more < 3 && !read.failed && from.After(historyLimit) && quizTraded(slots) < quizMinBars; more++ {
		earlier := from.Add(-time.Duration(quizBaseHistory(view.TF)) * step)
		if earlier.Before(historyLimit) {
			earlier = historyLimit
		}
		older, olderRead := readQuizSlots(ctx, src, r.Series, step, earlier, from)
		slots, from, read = append(older, slots...), earlier, read.and(olderRead)
	}
	before := len(slots)

	var notes []string
	if r.afterCapped {
		notes = append(notes, "문제 시점 뒤 봉은 "+strconv.Itoa(quizMaxAfter)+"개까지만 표시합니다.")
	}
	slots, read = append(slots, after...), read.and(afterRead)
	if !read.unsupported {
		for _, slot := range slots {
			if slot.S == "unread" || slot.S == "unknown" {
				reply.MissingBars++
			}
		}
	}
	reply.Missing = reply.MissingBars > 0
	if fill && !read.unsupported {
		reply.Wait, reply.Gained = read.failed || read.again, read.gained
	}

	// Keep slots before the first stored bar only as far back as a focus or anchor needs them.
	first := slices.IndexFunc(slots, func(b jBar) bool { return b.S == "ok" })
	if first < 0 {
		switch {
		case read.unsupported:
			return without(quizChartUnserved)
		case read.failed:
			return without(quizChartUnread)
		}
		return without(quizChartEmpty)
	}
	if !earliest.IsZero() {
		if at := earliest.UTC().Truncate(step).Unix(); at >= slots[0].T && at < slots[first].T {
			first = int((at - slots[0].T) / int64(step/time.Second))
		}
	}
	// Judged before the cut: a confirmed no-trade slot left of the first bar is
	// known, though it is not drawn (hk 10411).
	solvable := quizSolvable(zones, slots[:before], cut, step)
	reply.Solvable = &solvable
	allSlots := slots
	trimmed := slots[:first]
	slots, before = slots[first:], max(before-first, 0)

	notes = append(notes, quizZoneNotes(zones, trimmed, slots, before)...)
	if !reply.Revealed && reply.Missing && len(notes) == 0 {
		// The only gaps are in the trimmed history. The status still needs a reason.
		notes = quizZoneNotes(zones, nil, allSlots, before+len(trimmed))
	}
	for i := range slots {
		if slots[i].S == "no_trade" || slots[i].S == "unread" {
			slots[i].S = "unknown"
		}
	}
	chart := &quizChart{TF: view.TF, Bars: slots, Items: items}
	return finishQuizChart(view, reply, chart, before, step, notes)
}

// finishQuizChart adds private marks only after reveal. A zero step preserves
// the stored open of a stock anchor (time.Time.Truncate(0) is an identity).
func finishQuizChart(view predictions.QuizView, reply quizChartReply, chart *quizChart, before int, step time.Duration, notes []string) quizChartReply {
	slots := chart.Bars
	if reply.Revealed {
		if len(slots) > before {
			chart.Cutoff = slots[before].T
		} else {
			notes = append(notes, "문제 시점 뒤 저장 봉이 아직 없습니다.")
		}
		chart.Spots = quizSpots(view.Items, step)
		if slices.ContainsFunc(chart.Spots, func(spot quizSpot) bool { return spot.T < slots[0].T }) {
			notes = append(notes, "차트 범위보다 앞선 근거입니다")
		}
		if chart.Market == "" || before < len(slots) {
			from := max(min(before, len(slots)-quizPlanMinWidth), 0)
			var mineFrom int64
			if chart.Market != "" {
				from = before
				mineFrom = chart.Cutoff
			}
			chart.Plans = quizPlans(view.Items, slots[from].T)
			for _, form := range quizForms(view) {
				if form.Kind == predictions.QuizPlan && form.Saved {
					chart.Mine = append(chart.Mine, quizPlan{Item: form.Seq, From: mineFrom, Entry: form.Entry, Stop: form.Stop, TP1: form.TP1, TP2: form.TP2})
				}
			}
		}
	}
	reply.Chart, reply.Notes = chart, append(reply.Notes, notes...)
	return reply
}

// Each paragraph can cite single bars and ranges. Use only explicit
// timestamps in the public prompt, since answer anchors are private.
var quizCitedTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2})?(?:Z|[+-]\d{2}:\d{2})|\d{4}-\d{2}-\d{2} \d{1,2}:\d{2} KST|\d{1,2}월 \d{1,2}일 \d{1,2}:\d{2} KST`)

// Two cited times are the ends of one range only when the words say so: a
// joiner between them, "A부터 … B까지" or "A와 B 사이". Else they are two bars.
const quizCitedBar = `^\s*(?:봉(?:\s*(?:시작|시가|종가|마감))?\s*)?`

var (
	quizRangeJoin    = regexp.MustCompile(quizCitedBar + `(?:부터|에서|~|∼|〜|–|—|-|→|to|through)\s*$`)
	quizRangeFrom    = regexp.MustCompile(quizCitedBar + `(?:부터|이후)`)
	quizRangeUntil   = regexp.MustCompile(quizCitedBar + `까지`)
	quizRangeAnd     = regexp.MustCompile(quizCitedBar + `(?:와|과)\s*$`)
	quizRangeBetween = regexp.MustCompile(quizCitedBar + `사이`)
)

func quizJoinsRange(between, after string) bool {
	return quizRangeJoin.MatchString(between) ||
		quizRangeFrom.MatchString(between) && quizRangeUntil.MatchString(after) ||
		quizRangeAnd.MatchString(between) && quizRangeBetween.MatchString(after)
}

// quizCitedAt reads one cited time. One without a year is the latest such time
// whose bar is not after the cutoff, since a question cites the bars it shows.
func quizCitedAt(stamp string, cut time.Time, step time.Duration) (time.Time, error) {
	switch {
	case !strings.HasSuffix(stamp, " KST"):
		at, err := time.Parse(time.RFC3339, stamp)
		if err != nil {
			at, err = time.Parse("2006-01-02T15:04Z07:00", stamp)
		}
		return at, err
	case !strings.Contains(stamp, "월"):
		return time.ParseInLocation("2006-01-02 15:04 KST", stamp, kst)
	}
	in := func(year int) (time.Time, error) {
		return time.ParseInLocation("2006 1월 2일 15:04 KST", strconv.Itoa(year)+" "+stamp, kst)
	}
	year := cut.In(kst).Year()
	if at, err := in(year); err == nil && !at.Truncate(step).After(cut) {
		return at, nil
	}
	return in(year - 1)
}

// quizCitedWindow is a cited bar, or a cited range from its first to its last.
type quizCitedWindow struct{ first, last time.Time }

// quizCitedWindows reads the prompt's bars and ranges as written, whether or not
// the chart shows them.
func quizCitedWindows(prompt string, cut time.Time, step time.Duration) []quizCitedWindow {
	var cited []quizCitedWindow
	for _, paragraph := range strings.Split(prompt, "\n\n") {
		end := -1 // where the previous cited time of this paragraph ends
		for _, m := range quizCitedTime.FindAllStringIndex(paragraph, -1) {
			at, err := quizCitedAt(paragraph[m[0]:m[1]], cut, step)
			if err != nil {
				end = -1
				continue
			}
			at = at.UTC().Truncate(step)
			if end >= 0 && quizJoinsRange(paragraph[end:m[0]], paragraph[m[1]:]) {
				w := &cited[len(cited)-1]
				if at.Before(w.first) {
					w.first = at
				}
				if at.After(w.last) {
					w.last = at
				}
			} else {
				cited = append(cited, quizCitedWindow{at, at})
			}
			end = m[1]
		}
	}
	// A range that ends at the cutoff ends with the last bar closed by then.
	for i, w := range cited {
		if w.first.Before(cut) && !w.last.Before(cut) {
			cited[i].last = cut.Add(-step)
		}
	}
	return cited
}

// quizQuestionZones is the question zone: the bars the prompt cites, as written,
// and every item's public focus range, clipped to the bars closed by the cutoff.
// A zone may lie partly or wholly off the chart.
func quizQuestionZones(prompt string, items []quizChartItem, cut time.Time, step time.Duration) []quizCitedWindow {
	last := cut.Add(-step)
	var zones []quizCitedWindow
	add := func(w quizCitedWindow) {
		if w.last.After(last) {
			w.last = last
		}
		if !w.first.After(w.last) {
			zones = append(zones, w)
		}
	}
	for _, w := range quizCitedWindows(prompt, cut, step) {
		add(w)
	}
	for _, item := range items {
		if f := item.Focus; f != nil {
			add(quizCitedWindow{time.Unix(f.First, 0).UTC(), time.Unix(f.Last, 0).UTC()})
		}
	}
	return zones
}

// quizSolvable requires the question and two context slots on either side,
// up to the last slot before the cutoff. History is a contiguous slot grid.
func quizSolvable(zones []quizCitedWindow, history []jBar, cut time.Time, step time.Duration) bool {
	if len(zones) == 0 || len(history) == 0 {
		return false
	}
	first, last := history[0].T, history[len(history)-1].T
	seconds := int64(step / time.Second)
	for _, zone := range zones {
		from := zone.first.Add(-2 * step).Unix()
		until := min(zone.last.Add(2*step).Unix(), cut.Add(-step).Unix())
		if from < first || until > last {
			return false
		}
		for _, slot := range history[(from-first)/seconds : (until-first)/seconds+1] {
			if slot.S == "unread" || slot.S == "unknown" {
				return false
			}
		}
	}
	return true
}

// quizZoneCount is what one zone of the drawn history lacks: unread bars, and
// empty bars (answered as not stored) with the first and last of them.
type quizZoneCount struct {
	unread, empty         int
	firstEmpty, lastEmpty time.Time
}

func (c *quizZoneCount) add(slot jBar) {
	switch slot.S {
	case "unread":
		c.unread++
	case "unknown":
		at := time.Unix(slot.T, 0).UTC()
		if c.empty == 0 {
			c.firstEmpty = at
		}
		c.lastEmpty = at
		c.empty++
	}
}

// quizZoneNotes says what the drawn chart lacks, by zone, in table order (hk 9896).
// slots[:before] is the history; the rest are slots after the cutoff. trimmed is the
// history cut from the front, which the chart does not draw: each unread one counts
// in the question zone when it lies in one, else in the reference zone (hk 9901).
// A no-trade slot is neither unread nor empty.
func quizZoneNotes(zones []quizCitedWindow, trimmed, slots []jBar, before int) []string {
	inQuestion := func(t int64) bool {
		return slices.ContainsFunc(zones, func(w quizCitedWindow) bool {
			return w.first.Unix() <= t && t <= w.last.Unix()
		})
	}
	var question, reference, after quizZoneCount
	for _, slot := range trimmed {
		if slot.S != "unread" {
			continue
		}
		if inQuestion(slot.T) {
			question.unread++
		} else {
			reference.unread++
		}
	}
	for i, slot := range slots {
		switch {
		case i >= before:
			after.add(slot)
		case inQuestion(slot.T):
			question.add(slot)
		default:
			reference.add(slot)
		}
	}

	var notes []string
	if question.unread > 0 {
		notes = append(notes, "문제 구간의 봉 "+strconv.Itoa(question.unread)+"개를 읽지 못했습니다. 잠시 뒤 다시 열어 주세요.")
	}
	if question.empty > 0 {
		note := "문제 구간에 저장되지 않은 봉이 " + strconv.Itoa(question.empty) + "개 있습니다. "
		if question.firstEmpty.Equal(question.lastEmpty) {
			note += "봉 시작 " + quizBarTime(question.firstEmpty) + "."
		} else {
			note += "첫 빈 봉 " + quizBarTime(question.firstEmpty) + ", 마지막 빈 봉 " + quizBarTime(question.lastEmpty) + "."
		}
		notes = append(notes, note)
	}
	if reference.unread > 0 {
		notes = append(notes, "앞쪽 참고 봉 일부를 읽지 못했습니다.")
	}
	if reference.empty > 0 {
		notes = append(notes, "앞쪽 참고 봉 "+strconv.Itoa(reference.empty)+"개가 저장되어 있지 않습니다.")
	}
	if after.unread > 0 {
		notes = append(notes, "문제 시점 뒤 봉 "+strconv.Itoa(after.unread)+"개를 읽지 못했습니다.")
	}
	if after.empty > 0 {
		notes = append(notes, "문제 시점 뒤 봉 "+strconv.Itoa(after.empty)+"개가 저장되어 있지 않습니다.")
	}

	// The claim needs every question zone wholly on the drawn history.
	onChart := before > 0 && len(zones) > 0
	for _, w := range zones {
		onChart = onChart && w.first.Unix() >= slots[0].T && w.last.Unix() <= slots[before-1].T
	}
	if len(notes) > 0 && onChart && question.unread == 0 && question.empty == 0 {
		notes = append(notes, "문제 구간의 봉은 모두 있습니다.")
	}
	return notes
}

// quizSpots numbers every evidence anchor of every item, in item order.
func quizSpots(items []predictions.QuizItemView, step time.Duration) []quizSpot {
	var spots []quizSpot
	for _, item := range items {
		for _, a := range quizAnchors(item.Evidence) {
			spot := quizSpot{N: len(spots) + 1, Item: item.Seq, Shape: "bar", Kind: a.Kind,
				T: a.BarOpenAt.UTC().Truncate(step).Unix(), Price: a.Price}
			switch {
			case a.PriceHigh != "", a.Kind == "zone":
				spot.Shape, spot.High = "zone", a.PriceHigh
			case a.Kind == "level", a.Kind == "entry", a.Kind == "stop", a.Kind == "target":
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

// reward uses the stated R when the key supplies one.
func (k quizPlanKey) reward() string {
	if k.R != "" {
		return k.R
	}
	r, _, _ := k.rewards()
	return r
}

func (k quizPlanKey) rewards() (first, second, warning string) {
	positive := func(text string) *big.Rat {
		whole, fraction, _ := strings.Cut(strings.TrimPrefix(text, "+"), ".")
		if whole+fraction == "" || !decimalDigits(whole) || !decimalDigits(fraction) {
			return nil
		}
		if value, ok := exactPrice(text); ok && value.Sign() > 0 {
			return value
		}
		return nil
	}
	entry, stop, tp1 := positive(k.Entry), positive(k.Stop), positive(k.TP1)
	if entry == nil || stop == nil || tp1 == nil {
		return "", "", ""
	}
	risk := new(big.Rat).Sub(entry, stop)
	if risk.Sign() == 0 {
		return "", "", "손절가는 진입가와 달라야 합니다."
	}
	gain := new(big.Rat).Sub(tp1, entry)
	if gain.Sign() != risk.Sign() {
		return "", "", "손절가는 진입가를 사이에 두고 목표의 반대쪽이어야 합니다."
	}
	ratio := func(gain *big.Rat) string {
		return trimDecimal(new(big.Rat).Quo(gain, risk).FloatString(2))
	}
	first = ratio(gain)
	if tp2 := positive(k.TP2); tp2 != nil && tp2.Cmp(tp1) == risk.Sign() {
		second = ratio(new(big.Rat).Sub(tp2, entry))
	} else if k.TP2 != "" {
		warning = "2차 목표는 1차 목표보다 더 멀어야 합니다."
	}
	return first, second, warning
}

// quizPlanMinWidth is the fewest slots a plan box spans, so it can be seen when
// few bars follow the cutoff.
const quizPlanMinWidth = 12

func quizPlans(items []predictions.QuizItemView, from int64) []quizPlan {
	var plans []quizPlan
	for _, item := range items {
		var k quizPlanKey
		if item.Kind != predictions.QuizPlan || json.Unmarshal(item.AnswerKey, &k) != nil {
			continue
		}
		plans = append(plans, quizPlan{Item: item.Seq, From: from,
			Entry: k.Entry, Stop: k.Stop, TP1: k.TP1, TP2: k.TP2, R: k.reward(), Decision: quizDecisionText[k.Decision]})
	}
	return plans
}
