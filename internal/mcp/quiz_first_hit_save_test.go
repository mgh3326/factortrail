package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

// countingChartSource counts the bar reads of the stored-bar check. The reads
// are counted through a pointer so the value copy the server keeps still
// reports them.
type countingChartSource struct {
	structureChartSource
	reads *int
}

func (s countingChartSource) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	*s.reads++
	return s.structureChartSource.Bars(ctx, q)
}

// firstHitOutcomeSave is a save whose only item is an outcome_guess. The
// declared first_hit sits on the item, or inside its evidence when inEvidence
// is set. Synthetic data only.
func firstHitOutcomeSave(inEvidence bool) map[string]any {
	args := syntheticQuizSave()
	args["author"] = "writer-a"
	item := args["items"].([]map[string]any)[0]
	item["kind"] = "outcome_guess"
	item["answer_key"] = map[string]any{"direction": "up"}
	declared := map[string]any{"entry": "10", "stop": "9", "target": "11"}
	if inEvidence {
		item["evidence"].(map[string]any)["first_hit"] = declared
	} else {
		item["first_hit"] = declared
	}
	return args
}

// TestQuizSaveWithStoredBarsAcceptsFirstHitOnTheItem: with stored-bar checking
// on, a save that declares first_hit on the item reads the stored bars, then
// reaches the store, which stores the declaration once (hk 11278).
func TestQuizSaveWithStoredBarsAcceptsFirstHitOnTheItem(t *testing.T) {
	reads := 0
	store := &comparisonQuizFixture{}
	s := predServer(t, Options{Quiz: store, Chart: countingChartSource{reads: &reads}})
	if tr := s.call(t, "quiz_question_save", firstHitOutcomeSave(false)); tr.IsError {
		t.Fatalf("save refused: %s", tr.text())
	}
	if reads == 0 {
		t.Fatal("the stored-bar check read no bars")
	}
	if len(store.questions) != 1 {
		t.Fatalf("questions saved = %d, want 1", len(store.questions))
	}
	if got := string(store.questions[0].Items[0].FirstHit); got != `{"entry":"10","stop":"9","target":"11"}` {
		t.Errorf("first_hit stored as %s", got)
	}
}

// TestQuizSaveRefusesFirstHitInsideEvidenceBeforeAnyBarRead: a first_hit inside
// evidence is refused, before the stored bars are read and before the store is
// called. Over MCP the input schema closes evidence, so the refusal names the
// schema's extra property; the "not in its evidence" message is the
// normalization's, pinned by TestNormalizedRefusesFirstHitInsideEvidence.
func TestQuizSaveRefusesFirstHitInsideEvidenceBeforeAnyBarRead(t *testing.T) {
	reads := 0
	store := &comparisonQuizFixture{}
	s := predServer(t, Options{Quiz: store, Chart: countingChartSource{reads: &reads}})
	tr := s.call(t, "quiz_question_save", firstHitOutcomeSave(true))
	if !tr.IsError || !strings.Contains(tr.text(), "first_hit") {
		t.Fatalf("evidence first_hit not refused: isError=%v text=%q", tr.IsError, tr.text())
	}
	if reads != 0 {
		t.Errorf("the stored-bar check read %d bars before the refusal", reads)
	}
	if store.saved.Items != nil || len(store.questions) != 0 {
		t.Errorf("the store was called: saved = %+v, questions = %d", store.saved, len(store.questions))
	}
	if len(store.refused) != 1 || store.refused[0] != "writer-a" {
		t.Errorf("refusals = %v, want one from writer-a", store.refused)
	}
}
