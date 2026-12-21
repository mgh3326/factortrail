package mcp

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/criterionresults"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// resultsMemory serves synthetic saved data to criterionresults.Reader.
type resultsMemory struct {
	practice []predictions.TopDownPracticeRow
	journal  []predictions.TradeJournalEntry
	owners   []string
}

func (m *resultsMemory) ListCriterionVersions(_ context.Context, key string) ([]predictions.CriterionVersion, error) {
	if key != "learn-a" {
		return nil, nil
	}
	v := func(n int, stop string) predictions.CriterionVersion {
		return predictions.CriterionVersion{CriterionDraft: predictions.CriterionDraft{Key: key, StopRule: stop},
			Version: n, StrategyID: fmt.Sprintf("criterion.%s.v%d", key, n)}
	}
	return []predictions.CriterionVersion{v(1, "swing low"), v(2, "zone far side")}, nil
}

func (m *resultsMemory) ListOwnedTopDownPractice(_ context.Context, owner string) ([]predictions.TopDownPracticeRow, error) {
	m.owners = append(m.owners, owner)
	return m.practice, nil
}

func (m *resultsMemory) ListTradeJournalEntries(context.Context, string) ([]predictions.TradeJournalEntry, error) {
	return m.journal, nil
}

type noMockTrips struct{}

func (noMockTrips) MockRoundTrips(context.Context, *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
	return autotrader.Result{"data": []any{}, "next_cursor": nil, "truncated": false, "total": 0}, nil
}

func TestCriterionResultsTool(t *testing.T) {
	ref := predictions.CriterionRef{Key: "learn-a", Version: 1}
	opened := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	mem := &resultsMemory{
		practice: []predictions.TopDownPracticeRow{{Market: "upbit", Criterion: ref}},
		journal: []predictions.TradeJournalEntry{{Side: "long", EntryPrice: "100", ExitPrice: "104", InitialStop: "98",
			Quantity: "1", Fee: "0", Currency: "USDT", OpenedAt: opened, Criterion: ref}},
	}
	reader := criterionresults.Reader{Store: mem, Mock: noMockTrips{}}
	s := predServer(t, Options{CriterionResults: reader, OperatorEmails: []string{"Op@Example.com"}})

	tr := s.call(t, "criterion_results", map[string]any{"key": "learn-a"})
	out := decodeContent[criterionresults.Results](t, tr)
	if len(out.Versions) != 2 || out.Period != "all" || !slices.Equal(mem.owners, []string{"op@example.com"}) {
		t.Fatalf("out = %+v, owners %v", out, mem.owners)
	}
	one, two := out.Versions[0], out.Versions[1]
	if one.Practice.Count != 1 || one.Practice.UnknownR != 1 || one.Practice.AverageR != nil ||
		one.Journal.Count != 1 || *one.Journal.AverageR != "2.00" || *one.Journal.Currencies[0].PnL != "4" {
		t.Errorf("v1 = %+v %+v", one.Practice, one.Journal)
	}
	if two.Practice.Count != 0 || two.Journal.Count != 0 || len(two.Changes) != 1 || two.Changes[0].Field != "stop_rule" {
		t.Errorf("v2 = %+v", two)
	}
	// The unknown values are null and the absent runner is a message, not 0.
	for _, want := range []string{`"average_r":null`, `"win_rate":null`, `"message":"no runner yet"`, `"fills":null`, `"status":"no_runner"`} {
		if !strings.Contains(string(tr.StructuredContent), want) {
			t.Errorf("output lacks %s: %s", want, tr.StructuredContent)
		}
	}

	only := decodeContent[criterionresults.Results](t, s.call(t, "criterion_results", map[string]any{"key": "learn-a", "version": 2, "period": "month"}))
	if len(only.Versions) != 1 || only.Versions[0].Version != 2 || only.From == nil {
		t.Errorf("version and period = %+v", only)
	}
	for code, args := range map[predictions.CriterionError]map[string]any{
		predictions.CriterionNotFound:        {"key": "learn-b"},
		predictions.CriterionInvalidArgument: {"key": "learn-a", "period": "year"},
	} {
		got := s.call(t, "criterion_results", args)
		if !got.IsError || !strings.Contains(string(got.StructuredContent), code.Error()) {
			t.Errorf("%v: %s", args, got.StructuredContent)
		}
	}
}

func TestCriterionResultsNeedsOneOperator(t *testing.T) {
	reader := criterionresults.Reader{Store: &resultsMemory{}}
	for _, emails := range [][]string{nil, {"a@example.com", "b@example.com"}} {
		if names := toolNamesOf(t, predServer(t, Options{CriterionResults: reader, OperatorEmails: emails})); slices.Contains(names, "criterion_results") {
			t.Errorf("%v: listed", emails)
		}
	}
	// The criteria store alone does not list it.
	if names := toolNamesOf(t, predServer(t, Options{Criteria: &criteriaMemory{}, OperatorEmails: []string{"a@example.com"}})); slices.Contains(names, "criterion_results") {
		t.Errorf("listed without a results reader")
	}
}

func TestTopDownRecordTakesACriterionReference(t *testing.T) {
	fixTopDownClock(t)
	mem := &memTopDown{}
	s := topDownServer(t, mem, madeKlines{until: tdNow})
	trigger := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)

	plain := s.call(t, "chart_practice_topdown_record", topDownArgs(trigger))
	if plain.IsError || strings.Contains(string(plain.StructuredContent), "criterion") || !mem.rows[0].Criterion.IsZero() {
		t.Fatalf("without a reference: %s", plain.StructuredContent)
	}
	args := topDownArgs(trigger)
	args["criterion_key"], args["criterion_version"] = "learn-a", 2
	out := decodeContent[topDownRecordOut](t, s.call(t, "chart_practice_topdown_record", args))
	want := predictions.CriterionRef{Key: "learn-a", Version: 2}
	if mem.rows[1].Criterion != want || out.Row.CriterionKey != "learn-a" || out.Row.CriterionVersion != 2 {
		t.Fatalf("stored %+v, out %+v", mem.rows[1].Criterion, out.Row)
	}
	for _, half := range []map[string]any{{"criterion_key": "learn-a"}, {"criterion_version": 2}, {"criterion_key": "Bad Key", "criterion_version": 1}} {
		args := topDownArgs(trigger)
		for k, v := range half {
			args[k] = v
		}
		got := s.call(t, "chart_practice_topdown_record", args)
		if !got.IsError || !strings.Contains(fmt.Sprintf("%s", got.Content), codeInvalidArgument) {
			t.Errorf("%v: %+v", half, got)
		}
	}
	if len(mem.rows) != 2 {
		t.Errorf("stored %d rows", len(mem.rows))
	}
}
