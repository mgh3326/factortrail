package board

import (
	"math/big"
	"slices"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/topdown"
)

// The chart's detectors without a page or a server (hk 9225): the same pivot,
// order block, gap, pattern, channel and false-breakout rules the board draws,
// run on the closed bars of one series at a cutoff. Nothing here decides a
// structure; it only converts what buildChartData and detectFakeouts return.

// The board draws confirmed pivots and false breakouts without a rule id of
// their own; these name chartseries.Detect (2 left, 2 right) and
// detectFakeouts in the output.
const (
	pivotRule   = "pivot-v1"
	fakeoutRule = "fakeout-v1"
)

// AnnotationWindow is the chart's window ending at cutoff: the bars that open
// at or after from (zero for Binance, whose window is a bar count; see
// AnnotationFrom for its 15m time range) and, of those, the newest count. For
// Upbit count is the number of bar slots in the window; for stocks it is only
// an upper bound.
func AnnotationWindow(market, tf string, cutoff time.Time) (from time.Time, count int) {
	days := topdown.MarketDays(market, tf)
	if market == "binance" {
		return time.Time{}, binanceDisplayCount(tf, days)
	}
	from, _ = chartDateWindow(cutoff, days)
	step := chartMarketStep(market, tf)
	if step <= 0 {
		return from, 0
	}
	if cryptoMarket(market) {
		return from, int(cutoff.UTC().Truncate(step).Sub(from) / step)
	}
	// Session bars do not open on the UTC grid.
	return from, int(cutoff.Sub(from)/step) + 1
}

// AnnotationFrom is the instant before which no bar belongs to the window
// ending at cutoff: AnnotationWindow's from and, for Binance 15m, the start of
// the time range the board reads. It is zero for the other Binance timeframes.
func AnnotationFrom(market, tf string, cutoff time.Time) time.Time {
	from, count := AnnotationWindow(market, tf, cutoff)
	if market == "binance" && tf == "15m" {
		return binanceWindowFrom(tf, cutoff, count)
	}
	return from
}

// AnnotationTime is one instant in UTC and in KST.
type AnnotationTime struct {
	UTC time.Time `json:"utc"`
	KST string    `json:"kst"`
}

func annotationTime(t time.Time) *AnnotationTime {
	if t.IsZero() {
		return nil
	}
	return &AnnotationTime{UTC: t.UTC(), KST: t.In(kst).Format(time.RFC3339Nano)}
}

// Annotations is what the chart draws on the bars of one window. Every list is
// newest first and every price an exact decimal string.
type Annotations struct {
	BarsUsed       int
	FirstBarTime   *AnnotationTime
	LastBarTime    *AnnotationTime
	Pivots         []AnnotationPivot
	OrderBlocks    []AnnotationOrderBlock
	FairValueGaps  []AnnotationGap
	Patterns       []AnnotationPattern
	FalseBreakouts []AnnotationFalseBreakout
	Channel        *AnnotationChannel
}

type AnnotationPivot struct {
	Rule  string `json:"rule"`
	State string `json:"state"` // confirmed
	Kind  string `json:"kind"`  // high | low
	Scale string `json:"scale"` // major | minor
	// ClosedBeyond says a later bar closed beyond the price; the chart dims it.
	ClosedBeyond bool            `json:"closed_beyond"`
	Price        string          `json:"price"`
	BarTime      *AnnotationTime `json:"bar_time"`
	ConfirmedAt  *AnnotationTime `json:"confirmed_at"`
}

type AnnotationOrderBlock struct {
	Rule          string                  `json:"rule"`
	State         string                  `json:"state"`
	Deepest       string                  `json:"deepest"`
	Side          string                  `json:"side"` // bull | bear
	BarTime       *AnnotationTime         `json:"bar_time"`
	EngulfBarTime *AnnotationTime         `json:"engulf_bar_time"`
	FormedAt      *AnnotationTime         `json:"formed_at"`
	EndBarTime    *AnnotationTime         `json:"end_bar_time,omitempty"`
	Top           string                  `json:"top"`
	Bottom        string                  `json:"bottom"`
	Stop          string                  `json:"stop"`
	T1            string                  `json:"t1,omitempty"`
	Ladder        []AnnotationLadderLevel `json:"ladder"`
	Swept         bool                    `json:"swept"`
	AtChannel     bool                    `json:"at_channel"`
}

type AnnotationLadderLevel struct {
	Name           string          `json:"name"`
	Percent        int             `json:"percent"`
	Price          string          `json:"price"`
	TouchedBarTime *AnnotationTime `json:"touched_bar_time,omitempty"`
}

type AnnotationGap struct {
	Rule        string          `json:"rule"`
	State       string          `json:"state"`
	Side        string          `json:"side"` // bull | bear
	BarTime     *AnnotationTime `json:"bar_time"`
	ConfirmedAt *AnnotationTime `json:"confirmed_at"`
	Top         string          `json:"top"`
	Mid         string          `json:"mid"`
	Bottom      string          `json:"bottom"`
	Stop        string          `json:"stop"`
	T1          string          `json:"t1"`
	// Reached holds the first bar of each state the gap has reached.
	Reached []AnnotationGapState `json:"reached"`
}

type AnnotationGapState struct {
	State   string          `json:"state"`
	BarTime *AnnotationTime `json:"bar_time"`
}

type AnnotationPattern struct {
	Rule     string `json:"rule"`
	Kind     string `json:"kind"`
	State    string `json:"state"`
	Rejected string `json:"rejected,omitempty"`
	// Combination is the Adam/Eve shape of a double top or bottom.
	Combination  string          `json:"combination,omitempty"`
	Retest       string          `json:"retest,omitempty"`
	FormedAt     *AnnotationTime `json:"formed_at"`
	ConfirmedAt  *AnnotationTime `json:"confirmed_at,omitempty"`
	StateBarTime *AnnotationTime `json:"state_bar_time,omitempty"`
	BreakBarTime *AnnotationTime `json:"break_bar_time,omitempty"`
	BreakSide    string          `json:"break_side,omitempty"` // up | down
	// Neckline is set for the rules that have one: the doubles, the cup and
	// head and shoulders.
	Neckline   string               `json:"neckline,omitempty"`
	Anchors    []AnnotationAnchor   `json:"anchors"`
	Levels     []AnnotationLevel    `json:"levels"`
	Boundaries []AnnotationBoundary `json:"boundaries,omitempty"`
}

type AnnotationAnchor struct {
	Role    string          `json:"role"` // first | middle | second | handle
	BarTime *AnnotationTime `json:"bar_time"`
	Price   string          `json:"price"`
}

type AnnotationLevel struct {
	Name  string `json:"name"`
	Price string `json:"price"`
}

type AnnotationPoint struct {
	Time  *AnnotationTime `json:"time"`
	Price string          `json:"price"`
}

// AnnotationBoundary is one straight line of a pattern, by its two points.
type AnnotationBoundary struct {
	Name   string             `json:"name"`
	Points [2]AnnotationPoint `json:"points"`
}

// AnnotationFalseBreakout is one confirmation bar and direction with every
// structure it took back, as the chart lists them.
type AnnotationFalseBreakout struct {
	Rule       string                `json:"rule"`
	State      string                `json:"state"`     // outcome so far
	Direction  string                `json:"direction"` // bull (long) | bear (short)
	BarTime    *AnnotationTime       `json:"bar_time"`
	Close      string                `json:"close"`
	Entry      string                `json:"entry,omitempty"`
	Stop       string                `json:"stop"`
	Target     string                `json:"target,omitempty"`
	TargetName string                `json:"target_name,omitempty"`
	R          string                `json:"r,omitempty"`
	Structures []AnnotationStructure `json:"structures"`
}

type AnnotationStructure struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Price string `json:"price"`
}

type AnnotationChannel struct {
	Rule      string             `json:"rule"`
	State     string             `json:"state"`     // valid | invalid | unverified
	Direction string             `json:"direction"` // rising | falling
	Upper     [2]AnnotationPoint `json:"upper"`
	Lower     [2]AnnotationPoint `json:"lower"`
}

// ChartAnnotations runs the chart's detectors on the closed bars of one series
// as of cutoff. market is a board market (upbit, binance, kr or us) and bars
// are the reader's rows of one venue and session. As on the board, the bars in
// the ChartMargin before the window are neighbours: pivots and patterns are
// detected with them, but nothing else reads them and they are not counted.
// Bars before the margin, and bars not closed at cutoff, are dropped. No saved
// line is read, so no false breakout of a drawn line is returned. It reads no
// clock and no server state.
func ChartAnnotations(market, symbol, tf string, cutoff time.Time, bars []chartseries.Bar) Annotations {
	out, d, in := drawnAnnotations(market, symbol, tf, cutoff, bars)
	if d != nil {
		out.FalseBreakouts = annotationFalseBreakouts(detectFakeouts(d, in, 0))
	}
	return out
}

// drawnAnnotations is ChartAnnotations without the false breakouts, and the
// chart they are detected on; d is nil when nothing is drawn.
func drawnAnnotations(market, symbol, tf string, cutoff time.Time, bars []chartseries.Bar) (Annotations, *chartData, chartInput) {
	out := Annotations{
		Pivots: []AnnotationPivot{}, OrderBlocks: []AnnotationOrderBlock{}, FairValueGaps: []AnnotationGap{},
		Patterns: []AnnotationPattern{}, FalseBreakouts: []AnnotationFalseBreakout{},
	}
	neighbours, window := annotationBars(market, tf, cutoff, bars)
	if len(window) == 0 {
		return out, nil, chartInput{}
	}
	out.BarsUsed = len(window)
	out.FirstBarTime, out.LastBarTime = annotationTime(window[0].At), annotationTime(window[len(window)-1].At)
	v, in := annotationChart(market, symbol, tf, cutoff, neighbours, window)
	d := v.Data
	if d == nil {
		return out, nil, chartInput{}
	}
	out.Pivots = annotationPivots(d, cutoff)
	out.OrderBlocks = annotationOrderBlocks(d)
	out.FairValueGaps = annotationGaps(d)
	out.Patterns = annotationPatterns(d)
	out.Channel = annotationChannel(d)
	return out, d, in
}

// annotationBars are the closed bars of the window as the chart reads them and
// those of the margin before it, both oldest first.
func annotationBars(market, tf string, cutoff time.Time, rows []chartseries.Bar) (neighbours, window []chartBar) {
	from := AnnotationFrom(market, tf, cutoff)
	_, count := AnnotationWindow(market, tf, cutoff)
	first := from.Add(-ChartMargin(market, tf))
	rows = slices.Clone(rows)
	slices.SortStableFunc(rows, func(a, b chartseries.Bar) int { return a.At.Compare(b.At) })
	q := chartseries.Request{Market: retroMarket(market), TF: tf}
	var previous *chartseries.Bar
	for i := range rows {
		b := rows[i]
		if b.End.IsZero() || b.End.After(cutoff) || b.At.Before(first) {
			continue
		}
		if bar := chartBarFromSeries(q, previous, b); b.At.Before(from) {
			neighbours = append(neighbours, bar)
		} else {
			window = append(window, bar)
		}
		previous = &rows[i]
	}
	if len(window) > count {
		window = window[len(window)-count:]
	}
	return neighbours, window
}

// annotationChart builds the chart of bars with now at cutoff, as a page with
// no saved line and no replay would. neighbours are the margin bars before the
// window.
func annotationChart(market, symbol, tf string, cutoff time.Time, neighbours, bars []chartBar) (*chartView, chartInput) {
	currency := "KRW"
	switch market {
	case "binance":
		currency = "USDT"
	case "us":
		currency = "USD"
	}
	q, series := practiceSeries(market, tf, practiceSeriesSession(market, tf, ""), slices.Concat(neighbours, bars))
	q.AsOf, q.Until, q.From = cutoff, cutoff, bars[0].At
	// The window starts where the board's does, so no pivot is centred on a
	// neighbour. The Binance chart has none and starts at its first bar.
	if from, _ := AnnotationWindow(market, tf, cutoff); !from.IsZero() {
		q.From = from
	}
	detection := chartseries.Detect(q, series)
	in := chartInput{
		bars: bars, step: chartMarketStep(market, tf), tf: tf, now: cutoff, continuous: cryptoMarket(market), currency: currency,
		pivots: chartPivotRows(detection.Pivots, currency), patterns: q.DetectPatterns(series, detection.Pivots),
		series: series, swings: detection.Pivots,
	}
	v := &chartView{Market: market, Symbol: symbol, TF: tf}
	buildChartData(v, in)
	return v, in
}

func annotationPivots(d *chartData, cutoff time.Time) []AnnotationPivot {
	out := []AnnotationPivot{}
	for _, p := range d.Pivots {
		if p.Provisional || p.confirmedAt.IsZero() || p.confirmedAt.After(cutoff) {
			continue
		}
		out = append(out, AnnotationPivot{
			Rule: pivotRule, State: "confirmed", Kind: p.Kind, Scale: p.Scale, ClosedBeyond: p.Dim, Price: p.P,
			BarTime: annotationTime(time.Unix(p.T, 0)), ConfirmedAt: annotationTime(p.confirmedAt),
		})
	}
	slices.Reverse(out)
	return out
}

func annotationSide(bull bool) string {
	if bull {
		return "bull"
	}
	return "bear"
}

func annotationOrderBlocks(d *chartData) []AnnotationOrderBlock {
	out := []AnnotationOrderBlock{}
	for i, j := range d.OB {
		ob := d.obBlocks[i]
		row := AnnotationOrderBlock{
			Rule: j.Rule, State: j.State, Deepest: j.Deepest, Side: annotationSide(ob.Bull),
			BarTime: annotationTime(time.Unix(j.T, 0)), EngulfBarTime: annotationTime(time.Unix(j.EngulfT, 0)),
			FormedAt: annotationTime(ob.FormedAt), EndBarTime: annotationTime(ob.EndAt),
			Top: exactDecimal(ob.Top), Bottom: exactDecimal(ob.Bottom), Stop: exactDecimal(ob.Stop), T1: exactDecimal(ob.T1),
			Swept: ob.Swept, AtChannel: ob.AtChannel,
		}
		for _, l := range ob.Ladder {
			row.Ladder = append(row.Ladder, AnnotationLadderLevel{Name: l.Name, Percent: l.Percent,
				Price: exactDecimal(l.Price), TouchedBarTime: annotationTime(l.TouchedAt)})
		}
		out = append(out, row)
	}
	slices.Reverse(out)
	return out
}

func annotationGaps(d *chartData) []AnnotationGap {
	out := []AnnotationGap{}
	for i, j := range d.FVG {
		g := d.fvgGaps[i]
		row := AnnotationGap{
			Rule: j.Rule, State: j.State, Side: annotationSide(g.Bull),
			BarTime: annotationTime(g.From), ConfirmedAt: annotationTime(g.Confirmed),
			Top: exactDecimal(g.Top), Mid: exactDecimal(g.Mid), Bottom: exactDecimal(g.Bottom),
			Stop: exactDecimal(g.Stop), T1: exactDecimal(g.T1), Reached: []AnnotationGapState{},
		}
		for state, at := range g.First {
			if !at.IsZero() {
				row.Reached = append(row.Reached, AnnotationGapState{
					State: fvgStateKeys[fvgPriceState(fvgState(state), g.Bull)], BarTime: annotationTime(at)})
			}
		}
		out = append(out, row)
	}
	slices.Reverse(out)
	return out
}

func annotationPatterns(d *chartData) []AnnotationPattern {
	out := []AnnotationPattern{}
	for _, j := range d.Patterns {
		out = append(out, annotationPattern(j))
	}
	slices.Reverse(out)
	return out
}

// annotationPattern carries the prices the chart's pattern list shows for j:
// its anchors, its levels (targets and stops of a boundary pattern only once it
// has broken) and its lines.
func annotationPattern(j jPattern) AnnotationPattern {
	p := j.source
	row := AnnotationPattern{
		Rule: j.Rule, Kind: j.Kind, State: j.State, Rejected: j.Rejected, Retest: p.Retest,
		FormedAt: annotationTime(p.FormedAt), ConfirmedAt: annotationTime(p.ConfirmedAt),
		StateBarTime: annotationTime(p.StateAt), BreakBarTime: annotationTime(p.BreakAt),
		Anchors: []AnnotationAnchor{}, Levels: []AnnotationLevel{},
	}
	if !p.BreakAt.IsZero() {
		row.BreakSide = "down"
		if p.BreakUp {
			row.BreakSide = "up"
		}
	}
	anchor := func(role string, at time.Time, price *big.Rat) {
		if price != nil {
			row.Anchors = append(row.Anchors, AnnotationAnchor{Role: role, BarTime: annotationTime(at), Price: exactDecimal(price)})
		}
	}
	anchor("first", p.FirstAt, p.First)
	anchor("middle", p.MiddleAt, p.Middle)
	anchor("second", p.SecondAt, p.Second)
	anchor("handle", p.HandleAt, p.Handle)
	level := func(name string, price *big.Rat) {
		if price != nil {
			row.Levels = append(row.Levels, AnnotationLevel{Name: name, Price: exactDecimal(price)})
		}
	}
	point := func(at time.Time, price *big.Rat) AnnotationPoint {
		return AnnotationPoint{Time: annotationTime(at), Price: exactDecimal(price)}
	}
	line := func(name string, l chartseries.DiamondLine) {
		row.Boundaries = append(row.Boundaries, AnnotationBoundary{Name: name,
			Points: [2]AnnotationPoint{point(l[0].At, l[0].Price), point(l[1].At, l[1].Price)}})
	}
	if p.Neckline != nil || p.HeadAndShoulders != nil {
		if j.neckline != nil {
			row.Neckline = exactDecimal(j.neckline)
		}
	} else {
		// A boundary pattern has no neckline; the chart's list shows the
		// price of the line it breaks, once there is one to show.
		level("break_line", j.neckline)
	}
	level("stop", p.Stop)
	level("min_target", p.MinTarget)
	level("max_target", p.MaxTarget)
	broken := !p.BreakAt.IsZero()
	if p.Double != nil {
		row.Combination = p.Double.Combination
		level("first_band", p.Double.First.Band)
		level("second_band", p.Double.Second.Band)
	}
	if l := p.Diamond; l != nil {
		level("height", l.Height)
		if broken {
			target, apex, swing := l.ShortTarget, l.ShortApexStop, l.ShortSwingStop
			if p.BreakUp {
				target, apex, swing = l.LongTarget, l.LongApexStop, l.LongSwingStop
			}
			level("target", target)
			level("apex_stop", apex)
			level("swing_stop", swing)
			if p.DiamondTrades != nil {
				_, second := chartseries.DiamondTargets(p.DiamondEntry, l.Height, p.BreakUp)
				level("second_target", second)
			}
		}
		if j.Congestion != nil {
			row.Levels = append(row.Levels, AnnotationLevel{Name: "prior_congestion", Price: j.Congestion.Price})
		}
		line("upper_left", l.UpperLeft)
		line("upper_right", l.UpperRight)
		line("lower_left", l.LowerLeft)
		line("lower_right", l.LowerRight)
	}
	if l := p.Lines; l != nil {
		level("height", l.Height)
		if broken {
			level("target", l.Target)
			level("pivot_stop", l.PivotStop)
			level("line_stop", l.LineStop)
		}
		line("upper", l.Upper)
		line("lower", l.Lower)
	}
	if l := p.Continuation; l != nil {
		level("pole_length", l.PoleLength)
		if broken {
			level("target", l.Target)
			level("boundary_stop", l.BoundaryStop)
			level("midpoint_stop", l.MidpointStop)
		}
		line("upper", l.Upper)
		line("lower", l.Lower)
	}
	if l := p.HeadAndShoulders; l != nil {
		level("height", l.Height)
		level("shoulder_stop", l.ShoulderStop)
		level("head_stop", l.HeadStop)
		if broken {
			level("target", l.Target)
		}
		line("neckline", l.Neckline)
	}
	return row
}

// annotationFalseBreakouts groups the candidates, oldest first, into the
// chart's rows: one per confirmation bar and direction.
func annotationFalseBreakouts(candidates []fakeoutCandidate) []AnnotationFalseBreakout {
	out := []AnnotationFalseBreakout{}
	for i, c := range candidates {
		if i == 0 || !c.At.Equal(candidates[i-1].At) || c.Direction != candidates[i-1].Direction {
			out = append(out, AnnotationFalseBreakout{
				Rule: fakeoutRule, State: c.Outcome.Event.Key, Direction: c.Direction, BarTime: annotationTime(c.At),
				Close: exactDecimal(c.Close), Entry: c.Outcome.Entry, Stop: exactDecimal(c.Stop),
				Target: exactDecimal(c.Target), TargetName: c.TargetName, R: c.Outcome.R,
			})
		}
		last := &out[len(out)-1]
		last.Structures = append(last.Structures, AnnotationStructure{Type: c.Kind, Name: c.Structure, Price: exactDecimal(c.Level)})
	}
	slices.Reverse(out)
	return out
}

func annotationChannel(d *chartData) *AnnotationChannel {
	c := d.Chan
	if c == nil {
		return nil
	}
	out := &AnnotationChannel{Rule: c.Rule, State: c.Validity, Direction: "falling"}
	for _, l := range c.Lines {
		if l.to.Cmp(l.from) > 0 {
			out.Direction = "rising"
		}
		points := [2]AnnotationPoint{
			{Time: annotationTime(time.Unix(l.T1, 0)), Price: exactDecimal(l.from)},
			{Time: annotationTime(time.Unix(l.T2, 0)), Price: exactDecimal(l.to)},
		}
		if l.Kind == "upper" {
			out.Upper = points
		} else {
			out.Lower = points
		}
	}
	return out
}
