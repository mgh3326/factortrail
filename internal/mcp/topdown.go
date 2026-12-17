package mcp

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/topdown"
)

// TopDownStore is the Factortrail-owned top-down practice record. The three
// tools below are listed only when Options.TopDown is set and there is exactly
// one operator address, whose rows are the only ones they write and read.
type TopDownStore interface {
	InsertAssistantTopDownPractice(context.Context, predictions.TopDownPracticeRow, string) (predictions.TopDownRecord, error)
	ListTopDownRecords(context.Context, predictions.TopDownFilter) ([]predictions.TopDownRecord, error)
	InsertTopDownReview(context.Context, string, predictions.TopDownReview) (predictions.TopDownReview, error)
	LatestTopDownReviews(context.Context, []int64) (map[int64]predictions.TopDownReview, error)
}

// soleOperator is the one configured operator address as rows store it. Zero or
// several different addresses give none.
func soleOperator(emails []string) (string, bool) {
	owner := ""
	for _, e := range emails {
		key := auth.PrincipalKey(e)
		if key == "" || key == owner {
			continue
		}
		if owner != "" {
			return "", false
		}
		owner = key
	}
	return owner, owner != ""
}

func topDownTools(store TopDownStore, klines KlineReader, owner string) []tool {
	return []tool{
		{"chart_practice_topdown_record", func(s *gmcp.Server, _ Retro) { registerTopDownRecord(s, store, klines, owner) }},
		{"chart_practice_topdown_list", func(s *gmcp.Server, _ Retro) { registerTopDownList(s, store, klines, owner) }},
		{"chart_practice_review", func(s *gmcp.Server, _ Retro) { registerTopDownReview(s, store, owner) }},
	}
}

// The round trip cost the list takes off every filled practice, as a share of
// the entry notional.
var topDownRoundTripCost = big.NewRat(1, 400)

// A trigger in [sealedFrom, sealedTo) on Binance lies inside a sealed test
// window.
var (
	sealedFrom = time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	sealedTo   = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
)

const sealedDateNote = "This date is inside a sealed test window (2026-07-01 to 2026-12-31 UTC)."
const sealedNote = sealedDateNote + " The row is stored."

func sealed(market string, times ...time.Time) bool {
	if market != "binance" {
		return false
	}
	for _, at := range times {
		if !at.Before(sealedFrom) && at.Before(sealedTo) {
			return true
		}
	}
	return false
}

type topDownRowOut struct {
	ID            int64     `json:"id"`
	Market        string    `json:"market"`
	Symbol        string    `json:"symbol"`
	HTF           string    `json:"htf"`
	HTFTrend      string    `json:"htf_trend"`
	ZoneTF        string    `json:"zone_tf"`
	TriggerTF     string    `json:"trigger_tf"`
	ZoneStartAt   time.Time `json:"zone_start_at"`
	ZoneEndAt     time.Time `json:"zone_end_at"`
	ZoneTop       string    `json:"zone_top"`
	ZoneBottom    string    `json:"zone_bottom"`
	TriggerAt     time.Time `json:"trigger_at"`
	Direction     string    `json:"direction"`
	Entry         string    `json:"entry"`
	Stop          string    `json:"stop"`
	Target        string    `json:"target"`
	Target2       string    `json:"target2,omitempty"`
	Deadline      int       `json:"deadline"`
	Evidence      []string  `json:"evidence"`
	EvidenceOther string    `json:"evidence_other,omitempty"`
	Note          string    `json:"note"`
	OwnerEmail    string    `json:"owner_email"`
	SavedAt       time.Time `json:"saved_at"`
	Source        string    `json:"source"`
	SessionRef    string    `json:"session_ref,omitempty"`
	Platform      *string   `json:"platform,omitempty"`
}

func topDownOut(r predictions.TopDownRecord) topDownRowOut {
	return topDownRowOut{
		ID: r.ID, Market: r.Market, Symbol: r.Symbol, HTF: r.HTF, HTFTrend: r.HTFTrend, ZoneTF: r.ZoneTF, TriggerTF: r.TriggerTF,
		ZoneStartAt: r.ZoneStartAt.UTC(), ZoneEndAt: r.ZoneEndAt.UTC(), ZoneTop: r.ZoneTop, ZoneBottom: r.ZoneBottom,
		TriggerAt: r.TriggerAt.UTC(), Direction: r.Direction, Entry: r.Entry, Stop: r.Stop, Target: r.Target, Target2: r.Target2,
		Deadline: r.Deadline, Evidence: r.Evidence, EvidenceOther: r.EvidenceOther, Note: r.Note, OwnerEmail: r.OwnerEmail,
		SavedAt: r.SavedAt.UTC(), Source: r.Source, SessionRef: r.SessionRef, Platform: r.Platform,
	}
}

type topDownRecordIn struct {
	Market        string   `json:"market"`
	Symbol        string   `json:"symbol"`
	HTF           string   `json:"htf"`
	HTFTrend      string   `json:"htf_trend"`
	ZoneTF        string   `json:"zone_tf"`
	TriggerTF     string   `json:"trigger_tf"`
	ZoneStartAt   string   `json:"zone_start_at"`
	ZoneEndAt     string   `json:"zone_end_at"`
	ZoneTop       string   `json:"zone_top"`
	ZoneBottom    string   `json:"zone_bottom"`
	TriggerAt     string   `json:"trigger_at"`
	Direction     string   `json:"direction"`
	Entry         string   `json:"entry"`
	Stop          string   `json:"stop"`
	Target        string   `json:"target"`
	Target2       string   `json:"target2,omitempty"`
	Deadline      int      `json:"deadline"`
	Evidence      []string `json:"evidence"`
	EvidenceOther string   `json:"evidence_other,omitempty"`
	Note          string   `json:"note,omitempty"`
	SessionRef    string   `json:"session_ref,omitempty"`
	Platform      *string  `json:"platform,omitempty"`
}

type topDownRecordOut struct {
	Row topDownRowOut `json:"row"`
	// TriggerClosedAt is when the trigger bar closed; the row's trigger_at is
	// that bar's open time.
	TriggerClosedAt  time.Time `json:"trigger_closed_at"`
	SealedWindow     bool      `json:"sealed_window"`
	SealedWindowNote string    `json:"sealed_window_note,omitempty"`
}

func evidenceProp(desc string) *jsonschema.Schema {
	item := enumProp("", predictions.TopDownEvidenceKeys...)
	return &jsonschema.Schema{Type: "array", Items: item, Description: desc}
}

func registerTopDownRecord(s *gmcp.Server, store TopDownStore, klines KlineReader, owner string) {
	no := false
	yes := true
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "chart_practice_topdown_record",
		Description: "Store one three-timeframe (top-down) practice plan from a chart replay and return the stored row. It appears in the board's practice journal. " +
			"The checks are those of the board's own practice form. Only market binance takes a practice: htf 1d, then zone_tf and trigger_tf from 12h, 4h and 1h with the zone longer than the trigger. " +
			"trigger_at is the replay cutoff: the instant the replay was stopped. The trigger bar is the last trigger_tf bar closed at or before it, " +
			"and the stored trigger_at is that bar's open time (trigger_closed_at says when it closed). The row is refused when that bar is missing. " +
			"zone_start_at and zone_end_at are the open times of two different closed zone_tf bars, ending by the trigger close; zone_top and zone_bottom are the box prices. " +
			"Prices are exact decimal strings. Rows are append-only. The outcome is not stored; chart_practice_topdown_list computes it.",
		InputSchema: closedObject(
			[]string{"market", "symbol", "htf", "htf_trend", "zone_tf", "trigger_tf", "zone_start_at", "zone_end_at",
				"zone_top", "zone_bottom", "trigger_at", "direction", "entry", "stop", "target", "deadline", "evidence"},
			map[string]*jsonschema.Schema{
				"market":         enumProp("Market of the chart.", "upbit", "binance", "kr", "us"),
				"symbol":         strProp("The board's symbol for the market, for example BTCUSDT on binance."),
				"htf":            strProp("Higher timeframe, for example 1d."),
				"htf_trend":      enumProp("Trend read on the higher timeframe.", topdown.Trends...),
				"zone_tf":        strProp("Middle timeframe the zone is drawn on, for example 4h."),
				"trigger_tf":     strProp("Lower timeframe of the trigger bar, for example 1h."),
				"zone_start_at":  rfc3339Prop("Open time of the first zone bar."),
				"zone_end_at":    rfc3339Prop("Open time of the last zone bar."),
				"zone_top":       decimalProp("Upper price of the zone."),
				"zone_bottom":    decimalProp("Lower price of the zone."),
				"trigger_at":     rfc3339Prop("Replay cutoff, not in the future."),
				"direction":      enumProp("bull is long, bear is short.", topdown.Directions...),
				"entry":          decimalProp("Limit entry price."),
				"stop":           decimalProp("Stop price."),
				"target":         decimalProp("First target; half exits here."),
				"target2":        decimalProp("Optional second target, beyond target."),
				"deadline":       intProp("Bars after the trigger bar the plan is observed for.", 1, predictions.PracticeMaxDeadline),
				"evidence":       evidenceProp("Grounds that agreed at this entry, each once."),
				"evidence_other": {Type: "string", MaxLength: intPtr(topdown.MaxEvidenceOther), Description: "Required with the ground other, and only with it."},
				"note":           {Type: "string", MaxLength: intPtr(topdown.MaxNote), Description: "Free note."},
				"platform":       enumProp("Optional platform used for practice.", "tradingview_replay", "tradingview_paper", "board", "other"),
				"session_ref":    {Type: "string", Pattern: predictions.SessionRefPattern, MaxLength: intPtr(predictions.MaxSessionRef), Description: "Optional label of the replay session, to list its rows together."},
			}),
		Annotations: &gmcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in topDownRecordIn) (*gmcp.CallToolResult, any, error) {
		out, err := recordTopDown(ctx, store, klines, owner, in)
		if err != nil {
			return nil, nil, err
		}
		return nil, out, nil
	})
}

func recordTopDown(ctx context.Context, store TopDownStore, klines KlineReader, owner string, in topDownRecordIn) (topDownRecordOut, error) {
	var none topDownRecordOut
	trim := strings.TrimSpace
	row := predictions.TopDownPracticeRow{
		Market: in.Market, Symbol: in.Symbol, Platform: in.Platform, HTF: trim(in.HTF), HTFTrend: trim(in.HTFTrend),
		ZoneTF: trim(in.ZoneTF), TriggerTF: trim(in.TriggerTF), Direction: trim(in.Direction),
		Entry: trim(in.Entry), Stop: trim(in.Stop), Target: trim(in.Target), Target2: trim(in.Target2),
		Deadline: in.Deadline, EvidenceOther: trim(in.EvidenceOther), Note: trim(in.Note),
	}
	if !topdown.ValidTimeframes(row.Market, row.HTF, row.ZoneTF, row.TriggerTF) {
		return none, toolErr(codeInvalidArgument, "htf, zone_tf and trigger_tf must be chart timeframes of the market, longest first: binance 1d, then two of 12h, 4h, 1h")
	}
	times := [3]time.Time{}
	for i, p := range []struct{ name, value string }{{"trigger_at", in.TriggerAt}, {"zone_start_at", in.ZoneStartAt}, {"zone_end_at", in.ZoneEndAt}} {
		at, err := time.Parse(time.RFC3339, p.value)
		if err != nil {
			return none, toolErr(codeInvalidArgument, p.name+" must be RFC3339")
		}
		times[i] = at.UTC()
	}
	cutoff := times[0]
	if cutoff.After(nowFunc()) {
		return none, toolErr(codeInvalidArgument, "trigger_at is in the future")
	}
	if klines == nil {
		return none, toolErr(codeNotConfigured, "the Binance kline reader is not configured")
	}
	window := func(tf string, until time.Time) ([]topdown.Bar, error) {
		bars, err := topdown.Window(ctx, klines, row.Symbol, tf, until)
		switch {
		case errors.Is(err, binancepublic.ErrInvalid):
			return nil, toolErr(codeInvalidArgument, "symbol is not a Binance spot symbol such as BTCUSDT")
		case err != nil:
			return nil, toolErr(codeUpstream, "Binance klines could not be read")
		case len(bars) == 0:
			return nil, toolErr(codeIncompleteHistory, "no closed "+tf+" bar at or before the cutoff")
		}
		return bars, nil
	}
	lower, err := window(row.TriggerTF, cutoff)
	if err != nil {
		return none, err
	}
	trigger := lower[len(lower)-1]
	// The newest bar returned is the trigger only if it is the one that closed
	// last: a gap at the cutoff would move the trigger to an older bar.
	if !trigger.End.Equal(cutoff.Truncate(topdown.Step(row.Market, row.TriggerTF))) {
		return none, toolErr(codeIncompleteHistory, "the last "+row.TriggerTF+" bar closed at or before the cutoff is missing; nothing was stored")
	}
	middle, err := window(row.ZoneTF, trigger.End)
	if err != nil {
		return none, err
	}
	row.TriggerAt = trigger.At
	zone := topdown.Corners{StartAt: times[1], EndAt: times[2], PriceA: trim(in.ZoneTop), PriceB: trim(in.ZoneBottom)}
	if failed := topdown.Check(&row, zone, in.Evidence, trigger, middle); failed != "" {
		return none, toolErr(codeInvalidArgument, failed)
	}
	row.OwnerEmail = owner
	stored, err := store.InsertAssistantTopDownPractice(ctx, row, in.SessionRef)
	if err != nil {
		return none, predictionStoreError(err)
	}
	out := topDownRecordOut{Row: topDownOut(stored), TriggerClosedAt: trigger.End.UTC()}
	if sealed(row.Market, cutoff, times[1], times[2], stored.ZoneStartAt, stored.ZoneEndAt, stored.TriggerAt, trigger.End) {
		out.SealedWindow, out.SealedWindowNote = true, sealedNote
	}
	return out, nil
}

type topDownListIn struct {
	Market     string  `json:"market,omitempty"`
	Symbol     string  `json:"symbol,omitempty"`
	SessionRef string  `json:"session_ref,omitempty"`
	SavedFrom  *string `json:"saved_from,omitempty"`
	SavedTo    *string `json:"saved_to,omitempty"`
	Limit      *int    `json:"limit,omitempty"`
}

// topDownOutcomeOut is the outcome of a row, evaluated when it is read.
type topDownOutcomeOut struct {
	Event       string     `json:"event"`
	At          *time.Time `json:"at,omitempty"`
	EntryFilled bool       `json:"entry_filled"`
	EntryPrice  string     `json:"entry_price,omitempty"`
	EntryAt     *time.Time `json:"entry_at,omitempty"`
	Target1Hit  bool       `json:"target1_hit"`
	Target2Hit  bool       `json:"target2_hit"`
	StopHit     bool       `json:"stop_hit"`
	// Ambiguous: the stop and a target were both in one bar; the stop is taken.
	Ambiguous  bool   `json:"ambiguous"`
	RAfterCost string `json:"r_after_cost,omitempty"`
	Reason     string `json:"reason,omitempty"`

	netR *big.Rat // set for a decided row only
}

type topDownReviewOut struct {
	ID              int64     `json:"id"`
	PracticeID      int64     `json:"practice_id"`
	StopReason      string    `json:"stop_reason"`
	Lesson          string    `json:"lesson"`
	ReentryEvidence []string  `json:"reentry_evidence"`
	SavedAt         time.Time `json:"saved_at"`
}

func reviewOut(r predictions.TopDownReview) topDownReviewOut {
	reentry := r.ReentryEvidence
	if reentry == nil {
		reentry = []string{}
	}
	return topDownReviewOut{ID: r.ID, PracticeID: r.PracticeID, StopReason: r.StopReason, Lesson: r.Lesson,
		ReentryEvidence: reentry, SavedAt: r.SavedAt.UTC()}
}

type topDownListRow struct {
	topDownRowOut
	EvidenceCount int               `json:"evidence_count"`
	Outcome       topDownOutcomeOut `json:"outcome"`
	Review        *topDownReviewOut `json:"review"`
}

// topDownAggregate sums the returned rows of one group. A row is decided when
// its entry filled and it has exited.
type topDownAggregate struct {
	Group    string  `json:"group"`
	Rows     int     `json:"rows"`
	Decided  int     `json:"decided"`
	WinRate  *string `json:"win_rate"`
	AverageR *string `json:"average_r"`

	wins int
	sum  big.Rat
}

func (a *topDownAggregate) add(o topDownOutcomeOut) {
	a.Rows++
	if o.netR == nil {
		return
	}
	a.Decided++
	if o.netR.Sign() > 0 {
		a.wins++
	}
	a.sum.Add(&a.sum, o.netR)
}

func (a *topDownAggregate) finish() {
	if a.Decided == 0 {
		return
	}
	rate := big.NewRat(int64(a.wins), int64(a.Decided)).FloatString(4)
	average := new(big.Rat).Quo(&a.sum, big.NewRat(int64(a.Decided), 1)).FloatString(2)
	a.WinRate, a.AverageR = &rate, &average
}

type topDownListOut struct {
	Count       int              `json:"count"`
	EvaluatedAt time.Time        `json:"evaluated_at"`
	Rows        []topDownListRow `json:"rows"`
	// Truncated: more rows match than were returned, so the aggregates cover
	// only the returned ones.
	Truncated       bool                `json:"truncated"`
	ByEvidenceCount []*topDownAggregate `json:"by_evidence_count"`
	BySource        []*topDownAggregate `json:"by_source"`
}

const (
	defaultTopDownList = 50
	maxTopDownList     = 200
)

func registerTopDownList(s *gmcp.Server, store TopDownStore, klines KlineReader, owner string) {
	yes := true
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "chart_practice_topdown_list",
		Description: "List stored top-down practice plans, newest first, each with evidence_count, its latest review and its outcome evaluated now from Binance bars; nothing is stored. " +
			"saved_from is inclusive and saved_to exclusive, both on saved_at. " +
			"outcome.event is pending, not_entered, stopped, tp1_then_stop, tp1_then_tp2, deadline_exit or unknown (bars are missing or cannot be read, with a reason). " +
			"r_after_cost is in multiples of the initial risk, after a 0.25% round-trip cost on the entry price for a filled entry; a plan that ended without a fill is 0.00 and a pending or unknown one has none. " +
			"by_evidence_count (1, 2, 3+) and by_source (board, assistant) cover the returned rows: decided rows are those that filled and exited, win_rate is the share of decided rows with r_after_cost above 0 and average_r their mean. Both are null while nothing is decided.",
		InputSchema: closedObject(nil, map[string]*jsonschema.Schema{
			"market":      enumProp("Market filter.", "upbit", "binance", "kr", "us"),
			"symbol":      strProp("Symbol filter, for example BTCUSDT."),
			"session_ref": {Type: "string", MaxLength: intPtr(predictions.MaxSessionRef), Description: "Replay session filter."},
			"saved_from":  rfc3339Prop("Earliest saved_at, inclusive."),
			"saved_to":    rfc3339Prop("Latest saved_at, exclusive."),
			"limit":       intProp("Rows to return, 1 to 200. Default 50.", 1, maxTopDownList),
		}),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in topDownListIn) (*gmcp.CallToolResult, any, error) {
		out, err := listTopDown(ctx, store, klines, owner, in)
		if err != nil {
			return nil, nil, err
		}
		return nil, out, nil
	})
}

func listTopDown(ctx context.Context, store TopDownStore, klines KlineReader, owner string, in topDownListIn) (topDownListOut, error) {
	var none topDownListOut
	limit := defaultTopDownList
	if in.Limit != nil {
		limit = *in.Limit
	}
	if limit < 1 || limit > maxTopDownList {
		return none, toolErr(codeInvalidArgument, "limit is 1 to 200")
	}
	f := predictions.TopDownFilter{Owner: owner, Market: in.Market, Symbol: in.Symbol, SessionRef: in.SessionRef, Limit: limit + 1}
	for _, p := range []struct {
		name string
		in   *string
		out  **time.Time
	}{{"saved_from", in.SavedFrom, &f.From}, {"saved_to", in.SavedTo, &f.To}} {
		if p.in == nil {
			continue
		}
		at, err := time.Parse(time.RFC3339, *p.in)
		if err != nil {
			return none, toolErr(codeInvalidArgument, p.name+" must be RFC3339")
		}
		at = at.UTC()
		*p.out = &at
	}
	records, err := store.ListTopDownRecords(ctx, f)
	if err != nil {
		return none, predictionStoreError(err)
	}
	now := nowFunc().UTC()
	out := topDownListOut{EvaluatedAt: now, Rows: []topDownListRow{},
		ByEvidenceCount: []*topDownAggregate{{Group: "1"}, {Group: "2"}, {Group: "3+"}},
		BySource:        []*topDownAggregate{{Group: predictions.TopDownSourceBoard}, {Group: predictions.TopDownSourceAssistant}},
	}
	if len(records) > limit {
		records, out.Truncated = records[:limit], true
	}
	ids := make([]int64, len(records))
	for i, r := range records {
		ids[i] = r.ID
	}
	reviews := map[int64]predictions.TopDownReview{}
	if len(ids) > 0 {
		if reviews, err = store.LatestTopDownReviews(ctx, ids); err != nil {
			return none, predictionStoreError(err)
		}
	}
	for _, r := range records {
		row := topDownListRow{topDownRowOut: topDownOut(r), EvidenceCount: len(r.Evidence),
			Outcome: evaluateTopDown(ctx, klines, r.TopDownPracticeRow, now)}
		if review, ok := reviews[r.ID]; ok {
			v := reviewOut(review)
			row.Review = &v
		}
		out.Rows = append(out.Rows, row)
		out.ByEvidenceCount[max(0, min(row.EvidenceCount, 3)-1)].add(row.Outcome)
		for _, a := range out.BySource {
			if a.Group == r.Source {
				a.add(row.Outcome)
			}
		}
	}
	out.Count = len(out.Rows)
	for _, a := range append(append([]*topDownAggregate(nil), out.ByEvidenceCount...), out.BySource...) {
		a.finish()
	}
	return out, nil
}

// evaluateTopDown scores one row with the board's rules and takes the round
// trip cost off a filled plan that has ended.
func evaluateTopDown(ctx context.Context, klines KlineReader, row predictions.TopDownPracticeRow, now time.Time) topDownOutcomeOut {
	unknown := func(reason string) topDownOutcomeOut { return topDownOutcomeOut{Event: "unknown", Reason: reason} }
	if row.Market != "binance" {
		return unknown("no bar source for this market")
	}
	if klines == nil {
		return unknown("the Binance kline reader is not configured")
	}
	bars, err := topdown.Observation(ctx, klines, row, now)
	if err != nil {
		return unknown("Binance klines could not be read")
	}
	o := topdown.Observe(row, bars, now)
	out := topDownOutcomeOut{Event: o.Event.Key, EntryFilled: o.EntryFilled, EntryPrice: o.EntryPrice,
		Target1Hit: o.Target1Hit, Target2Hit: o.Target2Hit, StopHit: o.StopHit, Ambiguous: o.Ambiguous}
	if !o.Event.At.IsZero() {
		at := o.Event.At.UTC()
		out.At = &at
	}
	if !o.EntryAt.IsZero() {
		at := o.EntryAt.UTC()
		out.EntryAt = &at
	}
	switch o.Event.Key {
	case "unavailable":
		out.Event, out.Reason = "unknown", "a bar in the observation window is missing or incomplete"
		if o.Event.At.IsZero() {
			out.Reason = "the trigger bar is missing from the exchange's bars"
		}
	case "pending":
		if !topdown.ObservationEnd(row).After(now) {
			out.Event, out.Reason = "unknown", "bars of the observation window are missing"
		}
	case "not_entered", "stopped", "tp1_then_stop", "tp1_then_tp2", "deadline_exit":
		if !o.EntryFilled {
			out.RAfterCost = "0.00"
			break
		}
		entry, entryOK := topdown.ExactPrice(o.EntryPrice)
		stop, stopOK := topdown.ExactPrice(row.Stop)
		if !entryOK || !stopOK || o.ExactR == nil || entry.Cmp(stop) == 0 {
			return unknown("the stored prices cannot be scored")
		}
		risk := new(big.Rat).Abs(new(big.Rat).Sub(entry, stop))
		cost := new(big.Rat).Quo(new(big.Rat).Mul(entry, topDownRoundTripCost), risk)
		out.netR = new(big.Rat).Sub(o.ExactR, cost)
		out.RAfterCost = out.netR.FloatString(2)
	}
	return out
}

type topDownReviewIn struct {
	PracticeID      int64    `json:"practice_id"`
	StopReason      string   `json:"stop_reason"`
	Lesson          string   `json:"lesson"`
	ReentryEvidence []string `json:"reentry_evidence,omitempty"`
}

func registerTopDownReview(s *gmcp.Server, store TopDownStore, owner string) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "chart_practice_review",
		Description: "Append a review of one stored top-down practice plan and return it. Reviews cannot be edited or deleted: a correction is a new review, and the list and the journal show the newest. " +
			"reentry_evidence, when a re-entry is considered, must include at least one ground the plan did not have.",
		InputSchema: closedObject([]string{"practice_id", "stop_reason", "lesson"}, map[string]*jsonschema.Schema{
			"practice_id":      {Type: "integer", Description: "id of the practice row."},
			"stop_reason":      enumProp("Why the plan was stopped.", predictions.TopDownStopReasons...),
			"lesson":           {Type: "string", MinLength: intPtr(1), MaxLength: intPtr(predictions.MaxLesson), Description: "What to do differently."},
			"reentry_evidence": evidenceProp("Optional grounds for a re-entry."),
		}),
		Annotations: &gmcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in topDownReviewIn) (*gmcp.CallToolResult, any, error) {
		stored, err := store.InsertTopDownReview(ctx, owner, predictions.TopDownReview{
			PracticeID: in.PracticeID, StopReason: in.StopReason, Lesson: strings.TrimSpace(in.Lesson), ReentryEvidence: in.ReentryEvidence,
		})
		if errors.Is(err, predictions.ErrNoPractice) {
			return nil, nil, toolErr(codeInvalidArgument, "practice_id names no stored practice")
		}
		if err != nil {
			return nil, nil, predictionStoreError(err)
		}
		return nil, reviewOut(stored), nil
	})
}
