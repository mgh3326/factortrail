package mcp

import (
	"cmp"
	"context"
	"errors"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// JournalStore is the Factortrail-owned trade journal. The board writes the
// entries; this server reads them and appends assessments, never edits one.
// The two tools below are listed only when Options.Journal is set and there is
// exactly one operator address.
type JournalStore interface {
	ListTradeJournalEntries(context.Context, string) ([]predictions.TradeJournalEntry, error)
	InsertTradeJournalAssessment(context.Context, predictions.TradeJournalAssessment) (predictions.TradeJournalAssessment, error)
	LatestTradeJournalAssessments(context.Context, string, []int64) (map[int64]predictions.TradeJournalAssessment, error)
}

const (
	defaultJournalList = 50
	maxJournalList     = 200
)

func journalTools(store JournalStore, owner string) []tool {
	return []tool{
		{"journal_list", func(s *gmcp.Server, _ Retro) { registerJournalList(s, store, owner) }},
		{"journal_assessment_save", func(s *gmcp.Server, _ Retro) { registerJournalAssessmentSave(s, store, owner) }},
	}
}

func journalStoreError(err error) error {
	if errors.Is(err, predictions.ErrTradeJournalNotFound) {
		return toolErr(codeNotFound, "no such journal entry")
	}
	return predictionStoreError(err)
}

type journalListIn struct {
	Symbol      string  `json:"symbol,omitempty"`
	Market      string  `json:"market,omitempty"`
	ReviewState string  `json:"review_state,omitempty"`
	ClosedFrom  *string `json:"closed_from,omitempty"`
	ClosedTo    *string `json:"closed_to,omitempty"`
	Limit       *int    `json:"limit,omitempty"`
	Cursor      string  `json:"cursor,omitempty"`
}

// journalDerivedOut is computed from the stored values when the row is read;
// a value that cannot be computed is null.
type journalDerivedOut struct {
	R         *string `json:"r"`
	Result    *string `json:"result"`
	PnL       *string `json:"pnl"`
	ReturnPct *string `json:"return_pct"`
}

type journalAssessmentOut struct {
	ID              int64     `json:"id"`
	EntryID         int64     `json:"entry_id"`
	EntryVersion    int       `json:"entry_version"`
	Author          string    `json:"author"`
	PlanBeforeEntry string    `json:"plan_before_entry"`
	StopRespected   string    `json:"stop_respected"`
	RRAtLeast15     string    `json:"rr_at_least_1_5"`
	WithHTFTrend    string    `json:"with_htf_trend"`
	GroundsCountOK  string    `json:"grounds_count_ok"`
	Findings        string    `json:"findings"`
	NextAction      string    `json:"next_action"`
	CreatedAt       time.Time `json:"created_at"`
}

type journalNonEntryReader interface {
	ListTradeJournalNonEntries(context.Context, string) ([]predictions.TradeJournalNonEntry, error)
}

type journalEntryOut struct {
	Plan                  *predictions.TradeJournalPlan           `json:"plan,omitempty"`
	PlanRecordedLate      bool                                    `json:"plan_recorded_late,omitempty"`
	PlanCutoff            *time.Time                              `json:"plan_cutoff,omitempty"`
	OperatorReview        *predictions.TradeJournalOperatorReview `json:"operator_review,omitempty"`
	EntryID               int64                                   `json:"entry_id"`
	Version               int                                     `json:"version"`
	OwnerEmail            string                                  `json:"owner_email"`
	Source                string                                  `json:"source"`
	SourceRef             string                                  `json:"source_ref"`
	Market                string                                  `json:"market"`
	Symbol                string                                  `json:"symbol"`
	Side                  string                                  `json:"side"`
	OpenedAt              time.Time                               `json:"opened_at"`
	ClosedAt              *time.Time                              `json:"closed_at"`
	EntryPrice            string                                  `json:"entry_price"`
	ExpectedEntryPrice    string                                  `json:"expected_entry_price,omitempty"`
	EntryPriceProvisional bool                                    `json:"entry_price_provisional,omitempty"`
	ExitPrice             string                                  `json:"exit_price"`
	InitialStop           string                                  `json:"initial_stop"`
	Targets               []string                                `json:"targets"`
	TPLevels              []predictions.TradeJournalTPLevel       `json:"tp_levels"`
	Quantity              string                                  `json:"quantity"`
	Fee                   string                                  `json:"fee"`
	PnL                   string                                  `json:"pnl"`
	Currency              string                                  `json:"currency"`
	Emotion               string                                  `json:"emotion"`
	Style                 string                                  `json:"style"`
	SetupTags             []string                                `json:"setup_tags"`
	EntryReason           string                                  `json:"entry_reason"`
	ExitReason            string                                  `json:"exit_reason"`
	Lesson                string                                  `json:"lesson"`
	ReviewState           string                                  `json:"review_state"`
	ReviewedAt            *time.Time                              `json:"reviewed_at"`
	SavedAt               time.Time                               `json:"saved_at"`
	Derived               journalDerivedOut                       `json:"derived"`
	Assessment            *journalAssessmentOut                   `json:"assessment"`
}

type journalListOut struct {
	NonEntries []predictions.TradeJournalNonEntry `json:"non_entries"`
	Count      int                                `json:"count"`
	Entries    []journalEntryOut                  `json:"entries"`
	// NextCursor is set when more entries match.
	NextCursor string `json:"next_cursor,omitempty"`
}

func assessmentOut(a predictions.TradeJournalAssessment) journalAssessmentOut {
	return journalAssessmentOut{
		ID: a.ID, EntryID: a.EntryID, EntryVersion: a.EntryVersion, Author: a.Author,
		PlanBeforeEntry: a.PlanBeforeEntry, StopRespected: a.StopRespected, RRAtLeast15: a.RRAtLeast15,
		WithHTFTrend: a.WithHTFTrend, GroundsCountOK: a.GroundsCountOK,
		Findings: a.Findings, NextAction: a.NextAction, CreatedAt: a.CreatedAt.UTC(),
	}
}

// journalDecimal writes a derived value as the board does: exact when the
// decimal terminates within places (0: any length), rounded to six otherwise.
func journalDecimal(v *big.Rat, places int) *string {
	if v == nil {
		return nil
	}
	digits, exact := v.FloatPrec()
	if !exact || (places > 0 && digits > places) {
		digits = 6
	}
	s := v.FloatString(digits)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "-0" {
		s = "0"
	}
	return &s
}

func journalEntryOutOf(e predictions.TradeJournalEntry) journalEntryOut {
	d := predictions.DeriveTradeJournal(e)
	out := journalEntryOut{
		EntryID: e.EntryID, Version: e.Version, OwnerEmail: e.OwnerEmail, Source: e.Source, SourceRef: e.SourceRef,
		Market: e.Market, Symbol: e.Symbol, Side: e.Side, OpenedAt: e.OpenedAt.UTC(), ClosedAt: e.ClosedAt,
		EntryPrice: e.EntryPrice, ExitPrice: e.ExitPrice, InitialStop: e.InitialStop,
		Targets: append([]string{}, e.Targets...), TPLevels: append([]predictions.TradeJournalTPLevel{}, e.TPLevels...),
		Quantity: e.Quantity, Fee: e.Fee, PnL: e.PnL, Currency: e.Currency, Emotion: e.Emotion, Style: e.Style,
		SetupTags: append([]string{}, e.SetupTags...), EntryReason: e.EntryReason, ExitReason: e.ExitReason,
		Lesson: e.Lesson, ReviewState: e.ReviewState, ReviewedAt: e.ReviewedAt, SavedAt: e.SavedAt.UTC(),
		// The board shows R to six decimals, PnL and return exact when they can be.
		Derived: journalDerivedOut{R: journalDecimal(d.R, 6), PnL: journalDecimal(d.PnL, 0), ReturnPct: journalDecimal(d.ReturnPct, 0)},
	}
	if e.EntryPriceProvisional {
		out.EntryPrice, out.ExpectedEntryPrice, out.EntryPriceProvisional = "", e.EntryPrice, true
	}
	out.Plan, out.OperatorReview = e.Plan, e.OperatorReview
	if e.Plan != nil {
		cutoff := e.PlanCutoff().UTC()
		out.PlanCutoff, out.PlanRecordedLate = &cutoff, e.PlanRecordedLate()
	}
	if d.Result != "" {
		out.Derived.Result = &d.Result
	}
	return out
}

func registerJournalList(s *gmcp.Server, store JournalStore, owner string) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "journal_list",
		Description: "List the operator's trade journal entries, newest entry first: the current version of each, deleted entries left out. " +
			"Read-only: entries are written on the board. closed_from is inclusive and closed_to exclusive, both on closed_at; either one leaves out open entries. " +
			"derived holds r (realized multiple of the initial risk), result (win, draw or loss), pnl and return_pct, computed when read; null when they cannot be. " +
			"assessment is the latest assistant assessment of the entry, or null; its entry_version may be older than the entry's version. " +
			"For an unconfirmed fill, entry_price is empty and expected_entry_price is provisional. " +
			"plan and operator_review are operator records. non_entries are considered setups without an entry, including rule_kept_skip. " +
			"limit and count include both kinds. Trade-only filters exclude non_entries. When next_cursor is present, pass it as cursor with the same filters for the next page.",
		InputSchema: closedObject(nil, map[string]*jsonschema.Schema{
			"symbol":       strProp("Symbol filter, matched exactly, for example BTCUSDT."),
			"market":       enumProp("Market filter.", predictions.TradeJournalMarkets...),
			"review_state": enumProp("Review state filter.", predictions.TradeJournalReviewStates...),
			"closed_from":  rfc3339Prop("Earliest closed_at, inclusive."),
			"closed_to":    rfc3339Prop("Latest closed_at, exclusive."),
			"limit":        intProp("Records to return, 1 to 200. Default 50.", 1, maxJournalList),
			"cursor":       {Type: "string", Pattern: `^[1-9][0-9]{0,17}$`, Description: "next_cursor of the previous page."},
		}),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in journalListIn) (*gmcp.CallToolResult, any, error) {
		out, err := listJournal(ctx, store, owner, in)
		if err != nil {
			return nil, nil, err
		}
		return nil, out, nil
	})
}

func listJournal(ctx context.Context, store JournalStore, owner string, in journalListIn) (journalListOut, error) {
	var none journalListOut
	limit := defaultJournalList
	if in.Limit != nil {
		limit = *in.Limit
	}
	if limit < 1 || limit > maxJournalList {
		return none, toolErr(codeInvalidArgument, "limit is 1 to 200")
	}
	var before int64
	if in.Cursor != "" {
		id, err := strconv.ParseInt(in.Cursor, 10, 64)
		if err != nil || id <= 0 {
			return none, toolErr(codeInvalidArgument, "cursor is not a next_cursor value")
		}
		before = id
	}
	var from, to *time.Time
	for _, p := range []struct {
		name string
		in   *string
		out  **time.Time
	}{{"closed_from", in.ClosedFrom, &from}, {"closed_to", in.ClosedTo, &to}} {
		if p.in == nil {
			continue
		}
		at, err := time.Parse(time.RFC3339, *p.in)
		if err != nil {
			return none, toolErr(codeInvalidArgument, p.name+" must be RFC3339")
		}
		*p.out = &at
	}
	entries, err := store.ListTradeJournalEntries(ctx, owner)
	if err != nil {
		return none, journalStoreError(err)
	}
	out := journalListOut{Entries: []journalEntryOut{}, NonEntries: []predictions.TradeJournalNonEntry{}}
	type record struct {
		id       int64
		entry    *predictions.TradeJournalEntry
		nonEntry *predictions.TradeJournalNonEntry
	}
	var records []record
	for i := range entries {
		e := &entries[i]
		switch {
		case before != 0 && e.EntryID >= before,
			in.Symbol != "" && e.Symbol != in.Symbol,
			in.Market != "" && e.Market != in.Market,
			in.ReviewState != "" && e.ReviewState != in.ReviewState,
			(from != nil || to != nil) && e.ClosedAt == nil,
			from != nil && e.ClosedAt.Before(*from),
			to != nil && !e.ClosedAt.Before(*to):
			continue
		}
		records = append(records, record{id: e.EntryID, entry: e})
	}
	if reader, ok := store.(journalNonEntryReader); ok && in.Market == "" && in.ReviewState == "" && from == nil && to == nil {
		nonEntries, err := reader.ListTradeJournalNonEntries(ctx, owner)
		if err != nil {
			return none, journalStoreError(err)
		}
		for i := range nonEntries {
			e := &nonEntries[i]
			if (before == 0 || e.ID < before) && (in.Symbol == "" || e.Symbol == in.Symbol) {
				records = append(records, record{id: e.ID, nonEntry: e})
			}
		}
		slices.SortFunc(records, func(a, b record) int { return cmp.Compare(b.id, a.id) })
	}
	if len(records) > limit {
		out.NextCursor = strconv.FormatInt(records[limit-1].id, 10)
		records = records[:limit]
	}
	var ids []int64
	for _, row := range records {
		if row.nonEntry != nil {
			out.NonEntries = append(out.NonEntries, *row.nonEntry)
		} else {
			out.Entries = append(out.Entries, journalEntryOutOf(*row.entry))
			ids = append(ids, row.id)
		}
	}
	if len(ids) > 0 {
		latest, err := store.LatestTradeJournalAssessments(ctx, owner, ids)
		if err != nil {
			return none, journalStoreError(err)
		}
		for i := range out.Entries {
			if a, ok := latest[out.Entries[i].EntryID]; ok {
				v := assessmentOut(a)
				out.Entries[i].Assessment = &v
			}
		}
	}
	out.Count = len(records)
	return out, nil
}

type journalAssessmentIn struct {
	EntryID         int64  `json:"entry_id"`
	EntryVersion    int    `json:"entry_version"`
	Author          string `json:"author"`
	PlanBeforeEntry string `json:"plan_before_entry"`
	StopRespected   string `json:"stop_respected"`
	RRAtLeast15     string `json:"rr_at_least_1_5"`
	WithHTFTrend    string `json:"with_htf_trend"`
	GroundsCountOK  string `json:"grounds_count_ok"`
	Findings        string `json:"findings"`
	NextAction      string `json:"next_action"`
}

func registerJournalAssessmentSave(s *gmcp.Server, store JournalStore, owner string) {
	no := false
	one := float64(1)
	grade := func(desc string) *jsonschema.Schema { return enumProp(desc, predictions.TradeJournalGradeValues...) }
	text := func(desc string, max int) *jsonschema.Schema {
		return &jsonschema.Schema{Type: "string", MinLength: intPtr(1), MaxLength: intPtr(max), Description: desc}
	}
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "journal_assessment_save",
		Description: "Append an assessment of one trade journal entry and return it. It is shown on the board under the operator's notes, labelled as an assistant assessment. " +
			"It never changes the entry. Assessments cannot be edited or deleted: a correction is a new one, and the list and the board show the newest. " +
			"Read the entry with journal_list first and pass its version as entry_version. Grade each criterion met, not_met or unknown; use unknown when the entry does not show it.",
		InputSchema: closedObject(
			[]string{"entry_id", "entry_version", "author", "plan_before_entry", "stop_respected", "rr_at_least_1_5",
				"with_htf_trend", "grounds_count_ok", "findings", "next_action"},
			map[string]*jsonschema.Schema{
				"entry_id":          {Type: "integer", Minimum: &one, Description: "entry_id of the journal entry."},
				"entry_version":     intProp("The entry version this assessment was written against.", 1, 1<<31-1),
				"author":            text("Who assesses, for example claude.", predictions.TradeJournalAuthorMax),
				"plan_before_entry": grade("The plan was written before the entry."),
				"stop_respected":    grade("The initial stop was kept."),
				"rr_at_least_1_5":   grade("The planned reward was at least 1.5 times the risk."),
				"with_htf_trend":    grade("The trade went with the higher-timeframe trend."),
				"grounds_count_ok":  grade("Enough independent grounds agreed at the entry."),
				"findings":          text("What the entry shows.", predictions.TradeJournalFindingsMax),
				"next_action":       text("One thing to do next time.", predictions.TradeJournalNextActionMax),
			}),
		Annotations: &gmcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in journalAssessmentIn) (*gmcp.CallToolResult, any, error) {
		stored, err := store.InsertTradeJournalAssessment(ctx, predictions.TradeJournalAssessment{
			EntryID: in.EntryID, EntryVersion: in.EntryVersion, OwnerEmail: owner, Author: strings.TrimSpace(in.Author),
			TradeJournalGrades: predictions.TradeJournalGrades{
				PlanBeforeEntry: in.PlanBeforeEntry, StopRespected: in.StopRespected, RRAtLeast15: in.RRAtLeast15,
				WithHTFTrend: in.WithHTFTrend, GroundsCountOK: in.GroundsCountOK,
			},
			Findings: strings.TrimSpace(in.Findings), NextAction: strings.TrimSpace(in.NextAction),
		})
		if err != nil {
			return nil, nil, journalStoreError(err)
		}
		return nil, assessmentOut(stored), nil
	})
}
