package mcp

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// Run the HTTP tools against the real SQL in CI using a disposable database.
func quizMCPDB(t *testing.T) *predictions.Store {
	t.Helper()
	dsn := os.Getenv("FACTORTRAIL_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("PostgreSQL test DSN is provided by CI")
	}
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	name := "ft_quiz_" + rand.Text()
	database := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+database); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+database+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	conn, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(ctx, "CREATE SCHEMA factortrail")
	_ = conn.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}
	store, err := predictions.Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestQuizWriterStatsCannotIdentifyQuestionBeforeReveal(t *testing.T) {
	s := predServer(t, Options{Quiz: quizMCPDB(t), Chart: structureChartSource{}})
	request := decode[predictions.QuizRequest](t, s.call(t, "quiz_request_create", map[string]any{
		"market": "binance", "concepts": []string{"support_resistance"}, "count": 1,
		"date_from": "2026-03-01T00:00:00Z", "date_to": "2026-03-02T00:00:00Z",
		"deadline": time.Now().Add(time.Hour).Format(time.RFC3339),
	}))
	args := syntheticQuizSave()
	args["author"], args["request_id"], args["round_key"] = "writer-a", request.ID, "writer-a-round"
	args["items"].([]map[string]any)[0]["lecture_tags"] = []int{19}
	saved := decode[predictions.QuizView](t, s.call(t, "quiz_question_save", args))
	listed := decode[quizListOut](t, s.call(t, "quiz_list", map[string]any{}))
	if len(listed.Questions) != 1 {
		t.Fatalf("quiz_list = %+v", listed)
	}
	q := listed.Questions[0]
	view := decode[predictions.QuizView](t, s.call(t, "quiz_get", map[string]any{"question_id": saved.ID}))
	if q.ID != view.ID || q.Author != "" || q.RoundKey != nil || view.Author != "" || view.RoundKey != nil ||
		len(view.Items[0].LectureTags) != 0 {
		t.Fatalf("blind list/get = %+v / %+v", q, view)
	}
	filter := map[string]any{
		"from": q.CreatedAt.Format(time.RFC3339Nano), "to": q.CreatedAt.Add(time.Microsecond).Format(time.RFC3339Nano),
		"request_id": request.ID,
	}
	type report struct {
		Writers []predictions.QuizWriterStats `json:"writers"`
	}
	blind := decode[report](t, s.call(t, "quiz_writer_stats", filter))
	if len(blind.Writers) != 0 {
		t.Fatalf("a timestamp and request identified the blind question's writer: %+v", blind)
	}
	decode[quizRevealOut](t, s.call(t, "quiz_reveal", map[string]any{"question_id": saved.ID}))
	revealed := decode[report](t, s.call(t, "quiz_writer_stats", filter))
	if len(revealed.Writers) != 1 || revealed.Writers[0].Author != "writer-a" || revealed.Writers[0].Written != 1 ||
		len(revealed.Writers[0].LectureTags) != 1 || revealed.Writers[0].LectureTags[0] != 19 {
		t.Fatalf("revealed cohort = %+v", revealed)
	}
}

func TestQuizArchiveToolsAgainstStore(t *testing.T) {
	store := quizMCPDB(t)
	s := predServer(t, Options{Quiz: store, Chart: structureChartSource{}})
	args := syntheticQuizSave()
	args["author"] = "writer-a"
	const secret = "private-key-and-note-marker"
	args["items"].([]map[string]any)[0]["explanation"] = secret
	old := decode[predictions.QuizView](t, s.call(t, "quiz_question_save", args))
	archive := map[string]any{"question_ids": []int64{old.ID, 999999}, "action": "archived",
		"reason": "repeat", "note": secret, "actor": "writer-a"}
	if tr := s.call(t, "quiz_archive", archive); !tr.IsError || !strings.Contains(tr.text(), "not_found · question_id 999999") {
		t.Fatalf("batch refusal = %s", tr.text())
	}
	view := decode[predictions.QuizView](t, s.call(t, "quiz_get", map[string]any{"question_id": old.ID}))
	if view.Archive != nil {
		t.Fatal("the failed batch archived its first question")
	}
	archive["question_ids"] = []int64{old.ID}
	out := decode[quizArchiveOut](t, s.call(t, "quiz_archive", archive))
	if len(out.Results) != 1 || out.Results[0].Status != "written" || out.Results[0].QuestionID != old.ID {
		t.Fatalf("archive = %+v", out)
	}
	if listed := decode[quizListOut](t, s.call(t, "quiz_list", map[string]any{})); listed.Count != 0 {
		t.Fatalf("default list = %+v", listed)
	}
	list := s.call(t, "quiz_list", map[string]any{"archived": true, "limit": 1})
	if listed := decode[quizListOut](t, list); listed.Count != 1 || listed.Questions[0].ID != old.ID {
		t.Fatalf("archive list = %+v", listed)
	}
	for _, tr := range []string{list.text(), s.call(t, "quiz_get", map[string]any{"question_id": old.ID}).text()} {
		if strings.Contains(tr, secret) || strings.Contains(tr, "answer_key") || strings.Contains(tr, `"note"`) {
			t.Fatalf("blind archive output leaked private fields: %s", tr)
		}
	}
	h, err := board.New(nil, board.WithQuiz(store))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/quiz?tab=archived", "/quiz/" + strconv.FormatInt(old.ID, 10)} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: "operator@example.com"}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), secret) {
			t.Fatalf("blind archive page %s: status=%d leaked private field=%v", path, w.Code, strings.Contains(w.Body.String(), secret))
		}
	}
	decode[quizArchiveOut](t, s.call(t, "quiz_archive", map[string]any{
		"question_ids": []int64{old.ID}, "action": "restored", "actor": "writer-a",
	}))
	args["replaces"] = old.ID
	new := decode[predictions.QuizView](t, s.call(t, "quiz_question_save", args))
	view = decode[predictions.QuizView](t, s.call(t, "quiz_get", map[string]any{"question_id": old.ID}))
	if view.Archive == nil || view.Archive.ReplacedBy == nil || *view.Archive.ReplacedBy != new.ID {
		t.Fatalf("replacement = %+v", view.Archive)
	}
}
