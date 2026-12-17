package mcp

import (
	"context"
	"crypto/rand"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// Run the HTTP tools against the real SQL in CI using a disposable database.
func TestQuizWriterStatsCannotIdentifyQuestionBeforeReveal(t *testing.T) {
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
	s := predServer(t, Options{Quiz: store, Chart: structureChartSource{}})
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
