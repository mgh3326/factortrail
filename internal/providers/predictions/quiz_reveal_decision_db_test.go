package predictions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const quizFirstHitsMigration = "0040_quiz_reveal_first_hits"

const missingFirstHitBarsReason = "저장된 봉이 없는 구간이 있어 먼저 닿은 쪽을 판정하지 못함"

// decisionQuiz is a resolved question with three declared first_hit items that
// the decision bars reach differently: stop, target and none.
func decisionQuiz(cutoff time.Time) QuizQuestion {
	evidence := json.RawMessage(`{"anchors":[{"bar_open_at":"` + cutoff.Add(-10*time.Hour).Format(time.RFC3339) + `"}]}`)
	item := func(levels string) QuizItem {
		return QuizItem{Concept: "channel", Kind: QuizOutcomeGuess, AnswerKey: json.RawMessage(`{"direction":"up"}`),
			FirstHit: json.RawMessage(levels), Evidence: evidence, Explanation: "x"}
	}
	return QuizQuestion{
		Author: "claude", Symbol: "UPBIT:BTCKRW", TF: "1h", CutoffAt: cutoff, OutcomeUntil: cutoff.Add(5 * time.Hour),
		Mode: QuizResolved, Prompt: "q1", RoundKey: "hk10204", Items: []QuizItem{
			item(`{"entry":"100","stop":"98","target":"106"}`),
			item(`{"entry":"100","stop":"90","target":"104"}`),
			item(`{"entry":"100","stop":"90","target":"110"}`),
		},
	}
}

// decisionBars fills the entry on the first bar, stops out item 1 on the
// second, reaches item 2's target on the second, and leaves item 3 untouched.
func decisionBars(cutoff time.Time) BarLookup {
	return func(_ context.Context, symbol, tf string, from, until time.Time) ([]QuizBar, error) {
		if symbol != "UPBIT:BTCKRW" || tf != "1h" {
			return nil, nil
		}
		var bars []QuizBar
		for open := from; open.Before(until); open = open.Add(time.Hour) {
			switch open.Sub(cutoff) {
			case 0:
				bars = append(bars, QuizBar{Low: "99", High: "103"})
			case time.Hour:
				bars = append(bars, QuizBar{Low: "97", High: "104"})
			default:
				bars = append(bars, QuizBar{Low: "101", High: "102"})
			}
		}
		return bars, nil
	}
}

func revealFirstHitsRaw(t *testing.T, s *Store, id int64) (string, map[string]map[string]any) {
	t.Helper()
	var raw *string
	if err := s.pool.QueryRow(t.Context(),
		`SELECT first_hits::text FROM factortrail.quiz_reveals WHERE question_id = $1::bigint`, id).Scan(&raw); err != nil {
		t.Fatalf("first_hits: %v", err)
	}
	if raw == nil {
		return "", nil
	}
	var out map[string]map[string]any
	if err := json.Unmarshal([]byte(*raw), &out); err != nil {
		t.Fatalf("first_hits %q: %v", *raw, err)
	}
	return *raw, out
}

func checkFirstHitValue(t *testing.T, seq string, got map[string]any, key, want string) {
	t.Helper()
	if len(got) != 1 || got[key] != want {
		t.Errorf("item %s decision = %v, want only %s=%q", seq, got, key, want)
	}
}

func TestQuizFirstHitsMigrationIsEmbedded(t *testing.T) {
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var sql string
	for _, m := range all {
		if m.Version == quizFirstHitsMigration {
			sql = m.SQL
		}
	}
	if sql == "" {
		t.Fatalf("migration %s is missing from the migration list", quizFirstHitsMigration)
	}
	for _, want := range []string{
		"ALTER TABLE factortrail.quiz_reveals ADD COLUMN first_hits jsonb",
		"CHECK (first_hits IS NULL OR jsonb_typeof(first_hits) = 'object')",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("migration lacks %q", want)
		}
	}
	if strings.Contains(strings.ToUpper(sql), "DEFAULT") || strings.Contains(strings.ToUpper(sql), "UPDATE ") {
		t.Error("migration must neither default nor backfill first_hits")
	}
	body, err := migrationFiles.ReadFile("migrations/down/" + quizFirstHitsMigration + ".sql")
	if err != nil {
		t.Fatal(err)
	}
	down := string(body)
	lock := strings.Index(down, "LOCK TABLE factortrail.quiz_reveals IN ACCESS EXCLUSIVE MODE")
	check := strings.Index(down, "WHERE first_hits IS NOT NULL")
	refuse := strings.Index(down, "RAISE EXCEPTION")
	drop := strings.Index(down, "DROP COLUMN first_hits")
	if lock < 0 || check <= lock || refuse <= check || drop <= refuse {
		t.Fatal("expected an exclusive lock, a non-null check and a refusal before the drop")
	}
}

func TestQuizFirstHitsMigrationDownGuardsStoredDecisions(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-72 * time.Hour)

	// A reveal made before the column existed reads as NULL and does not block
	// the rollback.
	old := saveQuiz(t, s, firstHitQuiz(cutoff))
	if _, err := s.pool.Exec(ctx, `INSERT INTO factortrail.quiz_reveals (question_id) VALUES ($1::bigint)`, old.Question.ID); err != nil {
		t.Fatal(err)
	}
	rollbackAfter(t, s, quizArchiveMigration)
	if err := s.MigrateDown(ctx, quizArchiveMigration); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateDown(ctx, quizFirstHitsMigration); err != nil {
		t.Fatalf("down with only a NULL first_hits row: %v", err)
	}
	var columns int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'factortrail' AND table_name = 'quiz_reveals' AND column_name = 'first_hits'`).Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("first_hits column after down = %d, %v; want 0", columns, err)
	}
	if _, err := s.Migrate(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}

	stored := saveQuiz(t, s, firstHitQuiz(cutoff))
	if _, _, err := s.RevealQuizQuestion(WithBarLookup(ctx, firstHitBars(cutoff)), stored.Question.ID); err != nil {
		t.Fatal(err)
	}
	rollbackAfter(t, s, quizArchiveMigration)
	if err := s.MigrateDown(ctx, quizArchiveMigration); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateDown(ctx, quizFirstHitsMigration); err == nil || !strings.Contains(err.Error(), "cannot be reversed") {
		t.Fatalf("down with a stored first_hits value = %v", err)
	}
	var raw *string
	if err := s.pool.QueryRow(ctx, `SELECT first_hits::text FROM factortrail.quiz_reveals WHERE question_id = $1::bigint`,
		stored.Question.ID).Scan(&raw); err != nil || raw == nil {
		t.Fatalf("stored first_hits after refused rollback = %v, %v", raw, err)
	}
}

func TestQuizRevealStoresFirstHitDecisions(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-72 * time.Hour)
	saved := saveQuiz(t, s, decisionQuiz(cutoff))
	id := saved.Question.ID

	before, err := s.QuizQuestionByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range before.Items {
		if item.FirstHitDecision != nil {
			t.Errorf("before reveal item %d has a decision: %+v", item.Seq, item.FirstHitDecision)
		}
	}
	beforeJSON, err := json.Marshal(before.View())
	if err != nil || strings.Contains(string(beforeJSON), "first_hit_decision") {
		t.Errorf("before reveal view holds first_hit_decision: %s, %v", beforeJSON, err)
	}

	if _, err := s.InsertQuizAnswer(ctx, QuizAnswer{QuestionID: id, ItemSeq: 2, AnsweredBy: AnsweredByOperator,
		Answer: json.RawMessage(`{"direction":"up","first_hit":"target"}`)}); err != nil {
		t.Fatal(err)
	}
	revealed, now, err := s.RevealQuizQuestion(WithBarLookup(ctx, decisionBars(cutoff)), id)
	if err != nil || !now {
		t.Fatalf("reveal = %v, %v", now, err)
	}
	if len(revealed.Grades) != 1 || revealed.Grades[0].ItemSeq != 2 || revealed.Grades[0].Result != ResultCorrect {
		t.Errorf("grades = %+v, want item 2 correct", revealed.Grades)
	}
	_, stored := revealFirstHitsRaw(t, s, id)
	if len(stored) != 3 {
		t.Fatalf("stored first_hits = %v, want 3 items", stored)
	}
	checkFirstHitValue(t, "1", stored["1"], "hit", "stop")
	checkFirstHitValue(t, "2", stored["2"], "hit", "target")
	checkFirstHitValue(t, "3", stored["3"], "hit", "none")

	want := []QuizFirstHitDecision{{Hit: "stop"}, {Hit: "target"}, {Hit: "none"}}
	view := revealed.View()
	for i, w := range want {
		if got := view.Items[i].FirstHitDecision; got == nil || *got != w {
			t.Errorf("revealed view item %d decision = %+v, want %+v", i+1, got, w)
		}
	}
	read, err := s.QuizQuestionByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	readView := read.View()
	for i, w := range want {
		if got := read.Items[i].FirstHitDecision; got == nil || *got != w {
			t.Errorf("read item %d decision = %+v, want %+v", i+1, got, w)
		}
		if got := readView.Items[i].FirstHitDecision; got == nil || *got != w {
			t.Errorf("read view item %d decision = %+v, want %+v", i+1, got, w)
		}
	}
	// Items 1 and 3 have no answer, and still carry their stored decision.
	if len(readView.Items[0].Answers) != 0 || len(readView.Items[2].Answers) != 0 {
		t.Errorf("items without answers = %d, %d", len(readView.Items[0].Answers), len(readView.Items[2].Answers))
	}
}

func TestQuizRevealStoresFirstHitReason(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-72 * time.Hour)
	saved := saveQuiz(t, s, firstHitQuiz(cutoff))
	id := saved.Question.ID
	gap := func(context.Context, string, string, time.Time, time.Time) ([]QuizBar, error) {
		return []QuizBar{{Low: "99", High: "103"}, {Low: "101", High: "102"}}, nil
	}
	revealed, _, err := s.RevealQuizQuestion(WithBarLookup(ctx, gap), id)
	if err != nil {
		t.Fatal(err)
	}
	_, stored := revealFirstHitsRaw(t, s, id)
	if len(stored) != 2 {
		t.Fatalf("stored first_hits = %v, want 2 items", stored)
	}
	for _, seq := range []string{"1", "2"} {
		checkFirstHitValue(t, seq, stored[seq], "reason", missingFirstHitBarsReason)
	}
	view := revealed.View()
	for i, item := range view.Items {
		got := item.FirstHitDecision
		if got == nil || got.Reason != missingFirstHitBarsReason || got.Hit != "" {
			t.Errorf("revealed view item %d decision = %+v, want the missing-bars reason", i+1, got)
		}
	}
}

func TestQuizRevealWritesEmptyObjectWhenNothingToDecide(t *testing.T) {
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-72 * time.Hour)
	t.Run("no declared part", func(t *testing.T) {
		s := migrated(t)
		saved := saveQuiz(t, s, dbQuiz())
		if _, _, err := s.RevealQuizQuestion(t.Context(), saved.Question.ID); err != nil {
			t.Fatal(err)
		}
		raw, stored := revealFirstHitsRaw(t, s, saved.Question.ID)
		if raw != "{}" || len(stored) != 0 {
			t.Errorf("first_hits = %q (%v), want {}", raw, stored)
		}
	})
	t.Run("live", func(t *testing.T) {
		s := migrated(t)
		q := firstHitQuiz(cutoff)
		q.Mode = QuizLive
		saved := saveQuiz(t, s, q)
		if _, _, err := s.RevealQuizQuestion(t.Context(), saved.Question.ID); err != nil {
			t.Fatal(err)
		}
		raw, stored := revealFirstHitsRaw(t, s, saved.Question.ID)
		if raw != "{}" || len(stored) != 0 {
			t.Errorf("first_hits = %q (%v), want {}", raw, stored)
		}
	})
}

func TestQuizRevealSecondCallKeepsStoredFirstHits(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-72 * time.Hour)
	saved := saveQuiz(t, s, firstHitQuiz(cutoff))
	id := saved.Question.ID
	if _, _, err := s.RevealQuizQuestion(WithBarLookup(ctx, firstHitBars(cutoff)), id); err != nil {
		t.Fatal(err)
	}
	before, stored := revealFirstHitsRaw(t, s, id)
	if len(stored) != 2 || stored["1"]["hit"] != "stop" || stored["2"]["hit"] != "stop" {
		t.Fatalf("first reveal stored %q", before)
	}
	reveals, grades := countRows(t, s, "quiz_reveals"), countRows(t, s, "quiz_grades")
	calls := 0
	opposite := func(_ context.Context, symbol, tf string, from, until time.Time) ([]QuizBar, error) {
		calls++
		return []QuizBar{{Low: "99", High: "103"}, {Low: "100", High: "107"}, {Low: "101", High: "102"},
			{Low: "101", High: "102"}, {Low: "101", High: "102"}}, nil
	}
	again, now, err := s.RevealQuizQuestion(WithBarLookup(ctx, opposite), id)
	if err != nil || now {
		t.Fatalf("second reveal = %v, %v; want revealedNow false", now, err)
	}
	if calls != 0 {
		t.Errorf("second reveal read bars %d times", calls)
	}
	after, _ := revealFirstHitsRaw(t, s, id)
	if after != before {
		t.Errorf("second reveal changed first_hits: %q -> %q", before, after)
	}
	if got := countRows(t, s, "quiz_reveals"); got != reveals {
		t.Errorf("second reveal wrote reveal rows: %d, want %d", got, reveals)
	}
	if got := countRows(t, s, "quiz_grades"); got != grades {
		t.Errorf("second reveal wrote grade rows: %d, want %d", got, grades)
	}
	for i := range again.View().Items {
		if d := again.View().Items[i].FirstHitDecision; d == nil || d.Hit != "stop" {
			t.Errorf("second reveal view item %d decision = %+v, want stop", i+1, d)
		}
	}
}

func TestQuizRevealFailedGradeLeavesNoRevealRow(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-72 * time.Hour)
	saved := saveQuiz(t, s, firstHitQuiz(cutoff))
	if _, err := s.InsertQuizAnswer(ctx, QuizAnswer{QuestionID: saved.Question.ID, ItemSeq: 1,
		AnsweredBy: AnsweredByOperator, Answer: json.RawMessage(`{"direction":"up","first_hit":"stop"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `ALTER TABLE factortrail.quiz_grades ADD CONSTRAINT test_failed_grade CHECK (false) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RevealQuizQuestion(WithBarLookup(ctx, firstHitBars(cutoff)), saved.Question.ID); err == nil {
		t.Fatal("reveal succeeded while its grade failed")
	}
	if reveals, grades := countRows(t, s, "quiz_reveals"), countRows(t, s, "quiz_grades"); reveals != 0 || grades != 0 {
		t.Errorf("failed reveal left %d reveals and %d grades, want none", reveals, grades)
	}
}

func TestQuizRevealWithoutFirstHitsReadsWithoutError(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-72 * time.Hour)
	saved := saveQuiz(t, s, firstHitQuiz(cutoff))
	// A reveal row from before the column existed.
	if _, err := s.pool.Exec(ctx, `INSERT INTO factortrail.quiz_reveals (question_id) VALUES ($1::bigint)`, saved.Question.ID); err != nil {
		t.Fatal(err)
	}
	raw, stored := revealFirstHitsRaw(t, s, saved.Question.ID)
	if raw != "" || stored != nil {
		t.Fatalf("first_hits = %q (%v), want NULL", raw, stored)
	}
	detail, err := s.QuizQuestionByID(ctx, saved.Question.ID)
	if err != nil || detail.RevealedAt == nil {
		t.Fatalf("read of a NULL first_hits row = revealed %v, %v", detail.RevealedAt != nil, err)
	}
	for _, item := range detail.Items {
		if item.FirstHitDecision != nil {
			t.Errorf("item %d of a NULL first_hits reveal has a decision: %+v", item.Seq, item.FirstHitDecision)
		}
	}
	view := detail.View()
	for _, item := range view.Items {
		if item.FirstHitDecision != nil {
			t.Errorf("item %d of a NULL first_hits view has a decision: %+v", item.Seq, item.FirstHitDecision)
		}
	}
	viewJSON, err := json.Marshal(view)
	if err != nil || strings.Contains(string(viewJSON), "first_hit_decision") {
		t.Errorf("NULL first_hits view holds first_hit_decision: %s, %v", viewJSON, err)
	}
}

func TestQuizViewHidesFirstHitDecisionBeforeReveal(t *testing.T) {
	decision := &QuizFirstHitDecision{Hit: firstHitStop}
	d := QuizDetail{
		Question: QuizQuestionRow{ID: 1, Mode: QuizResolved, TF: "1h"},
		Items: []QuizItemRow{{Seq: 1, Kind: QuizOutcomeGuess, AnswerKey: json.RawMessage(`{"direction":"up"}`),
			FirstHit: json.RawMessage(`{"entry":"100","stop":"98","target":"106"}`), FirstHitDecision: decision}},
	}
	if got := d.View().Items[0].FirstHitDecision; got != nil {
		t.Errorf("unrevealed view carries first_hit_decision: %+v", got)
	}
	raw, err := json.Marshal(d.View())
	if err != nil || strings.Contains(string(raw), "first_hit_decision") {
		t.Errorf("unrevealed view JSON holds first_hit_decision: %s, %v", raw, err)
	}
	at := time.Now().UTC()
	d.RevealedAt = &at
	if got := d.View().Items[0].FirstHitDecision; got == nil || *got != *decision {
		t.Errorf("revealed view decision = %+v, want %+v", got, decision)
	}
}
