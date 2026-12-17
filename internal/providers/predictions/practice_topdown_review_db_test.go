package predictions

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const topDownReviewVersion = "0017_chart_practice_top_down_review"

func TestTopDownReviewValidation(t *testing.T) {
	good := TopDownReview{PracticeID: 1, StopReason: "volatility", Lesson: "x", ReentryEvidence: []string{"sweep"}}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*TopDownReview){
		"id":       func(r *TopDownReview) { r.PracticeID = 0 },
		"reason":   func(r *TopDownReview) { r.StopReason = "" },
		"empty":    func(r *TopDownReview) { r.Lesson = "" },
		"long":     func(r *TopDownReview) { r.Lesson = strings.Repeat("가", MaxLesson+1) },
		"unlisted": func(r *TopDownReview) { r.ReentryEvidence = []string{"hope"} },
		"repeated": func(r *TopDownReview) { r.ReentryEvidence = []string{"fvg", "fvg"} },
	} {
		bad := good
		change(&bad)
		if err := bad.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := good.CheckNewGround([]string{"sweep", "fvg"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("re-entry without a new ground: %v", err)
	}
	if err := good.CheckNewGround([]string{"fvg"}); err != nil {
		t.Errorf("re-entry with a new ground: %v", err)
	}
	for ref, want := range map[string]bool{
		"": true, "tv:2026-12-17.a_b": true, strings.Repeat("a", 64): true,
		strings.Repeat("a", 65): false, "a b": false, "a/b": false, "a\n": false,
	} {
		if ValidSessionRef(ref) != want {
			t.Errorf("ValidSessionRef(%q) = %v", ref, !want)
		}
	}
}

func TestTopDownAssistantRowsAndReviews(t *testing.T) {
	owner := migrated(t)
	s := practiceServeStore(t, owner)
	ctx := context.Background()
	role := pgx.Identifier{owner.pool.Config().ConnConfig.Database + "_serve"}.Sanitize()
	// The deployment grant of docs/service.md for this migration.
	if _, err := owner.pool.Exec(ctx, "GRANT SELECT, INSERT ON factortrail.chart_practice_top_down_review TO "+role); err != nil {
		t.Fatal(err)
	}
	const login = "owner@example.com"
	row := validTopDownPracticeRow()
	row.OwnerEmail = login
	if err := s.InsertTopDownPractice(ctx, row); err != nil {
		t.Fatal(err)
	}
	saved, err := s.InsertAssistantTopDownPractice(ctx, row, "tv:1")
	if err != nil || saved.ID <= 0 || saved.SavedAt.IsZero() || saved.Source != TopDownSourceAssistant || saved.SessionRef != "tv:1" {
		t.Fatalf("assistant insert = %+v, %v", saved, err)
	}
	// The board's journal reads the assistant row like its own.
	journal, err := s.ListTopDownPractice(ctx, login, row.Market, row.Symbol, 0, 10)
	if err != nil || len(journal) != 2 || journal[0].ID != saved.ID {
		t.Fatalf("journal = %+v, %v", journal, err)
	}
	filter := TopDownFilter{Owner: login, Limit: 10}
	all, err := s.ListTopDownRecords(ctx, filter)
	if err != nil || len(all) != 2 || all[0].Source != "assistant" || all[1].Source != "board" || all[1].SessionRef != "" {
		t.Fatalf("records = %+v, %v", all, err)
	}
	later := saved.SavedAt.Add(time.Hour)
	for name, tc := range map[string]struct {
		change func(*TopDownFilter)
		want   int
	}{
		"market":      {func(f *TopDownFilter) { f.Market = "upbit" }, 0},
		"symbol":      {func(f *TopDownFilter) { f.Symbol = row.Symbol }, 2},
		"session":     {func(f *TopDownFilter) { f.SessionRef = "tv:1" }, 1},
		"from later":  {func(f *TopDownFilter) { f.From = &later }, 0},
		"from stored": {func(f *TopDownFilter) { f.From = &saved.SavedAt }, 1},
		"to stored":   {func(f *TopDownFilter) { f.To = &saved.SavedAt }, 1},
		"limit":       {func(f *TopDownFilter) { f.Limit = 1 }, 1},
		"other owner": {func(f *TopDownFilter) { f.Owner = "other@example.com" }, 0},
	} {
		f := filter
		tc.change(&f)
		if got, err := s.ListTopDownRecords(ctx, f); err != nil || len(got) != tc.want {
			t.Errorf("%s: %d rows, %v; want %d", name, len(got), err, tc.want)
		}
	}

	review := TopDownReview{PracticeID: saved.ID, StopReason: "entered_early", Lesson: "first"}
	if _, err := s.InsertTopDownReview(ctx, "other@example.com", review); !errors.Is(err, ErrNoPractice) {
		t.Errorf("another login's practice: %v", err)
	}
	missing := review
	missing.PracticeID = saved.ID + 1000
	if _, err := s.InsertTopDownReview(ctx, login, missing); !errors.Is(err, ErrNoPractice) {
		t.Errorf("missing practice: %v", err)
	}
	old := review
	old.ReentryEvidence = []string{"htf_zone"}
	if _, err := s.InsertTopDownReview(ctx, login, old); !errors.Is(err, ErrInvalid) {
		t.Errorf("re-entry without a new ground: %v", err)
	}
	first, err := s.InsertTopDownReview(ctx, login, review)
	if err != nil || first.ID <= 0 || first.SavedAt.IsZero() || len(first.ReentryEvidence) != 0 {
		t.Fatalf("review = %+v, %v", first, err)
	}
	correction := review
	correction.Lesson, correction.ReentryEvidence = "second", []string{"sweep"}
	if _, err := s.InsertTopDownReview(ctx, login, correction); err != nil {
		t.Fatal(err)
	}
	latest, err := s.LatestTopDownReviews(ctx, []int64{all[1].ID, saved.ID})
	if err != nil || len(latest) != 1 || latest[saved.ID].Lesson != "second" || !slices.Equal(latest[saved.ID].ReentryEvidence, []string{"sweep"}) {
		t.Fatalf("latest = %+v, %v", latest, err)
	}

	for _, sql := range []string{
		"UPDATE factortrail.chart_practice_top_down_review SET lesson = 'x'",
		"DELETE FROM factortrail.chart_practice_top_down_review",
		"TRUNCATE factortrail.chart_practice_top_down_review",
	} {
		if _, err := owner.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: %v", sql, err)
		}
		if _, err := s.pool.Exec(ctx, sql); err == nil {
			t.Errorf("serve role ran %s", sql)
		}
	}

	insert := func(id int64, reason, lesson string, reentry []string) error {
		_, err := owner.pool.Exec(ctx, `INSERT INTO factortrail.chart_practice_top_down_review
			(practice_id, stop_reason, lesson, reentry_evidence) VALUES ($1, $2, $3, $4)`, id, reason, lesson, reentry)
		return err
	}
	for name, tc := range map[string]struct {
		err  error
		code string
	}{
		"practice": {insert(saved.ID+1000, "other", "x", []string{}), "23503"},
		"reason":   {insert(saved.ID, "bad_luck", "x", []string{}), "23514"},
		"empty":    {insert(saved.ID, "other", "", []string{}), "23514"},
		"long":     {insert(saved.ID, "other", strings.Repeat("가", MaxLesson+1), []string{}), "23514"},
		"ground":   {insert(saved.ID, "other", "x", []string{"hope"}), "23514"},
	} {
		var pgErr *pgconn.PgError
		if !errors.As(tc.err, &pgErr) || pgErr.Code != tc.code {
			t.Errorf("%s: %v, want %s", name, tc.err, tc.code)
		}
	}
	for _, column := range []struct{ name, value string }{{"source", "other"}, {"session_ref", "a b"}} {
		// The append-only trigger refuses updates, so each CHECK is tried on insert.
		_, err := owner.pool.Exec(ctx, `INSERT INTO factortrail.chart_practice_top_down
			(market, symbol, htf, htf_trend, zone_tf, trigger_tf, zone_start_at, zone_end_at, zone_top, zone_bottom,
			 trigger_at, direction, entry, stop, target, deadline, evidence, note, owner_email, `+column.name+`)
			SELECT market, symbol, htf, htf_trend, zone_tf, trigger_tf, zone_start_at, zone_end_at, zone_top, zone_bottom,
			 trigger_at, direction, entry, stop, target, deadline, evidence, note, owner_email, $1
			FROM factortrail.chart_practice_top_down WHERE id = $2`, column.value, saved.ID)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Errorf("%s = %q: %v", column.name, column.value, err)
		}
	}
}

func TestTopDownReviewMigrationDownAndUp(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	migrations, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var review Migration
	for _, migration := range migrations {
		if migration.Version > topDownReviewVersion {
			break
		}
		if migration.Version == topDownReviewVersion {
			// A row stored before this migration becomes a board row.
			review = migration
			if err := s.InsertTopDownPractice(ctx, validTopDownPracticeRow()); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.applyOne(ctx, migration); err != nil {
			t.Fatal(err)
		}
	}
	if review.Version == "" {
		t.Fatalf("missing migration %s", topDownReviewVersion)
	}
	rows, err := s.ListTopDownRecords(ctx, TopDownFilter{Owner: "owner@example.com", Limit: 10})
	if err != nil || len(rows) != 1 || rows[0].Source != TopDownSourceBoard || rows[0].SessionRef != "" {
		t.Fatalf("earlier row = %+v, %v", rows, err)
	}
	// Board rows alone do not stop the way down.
	if err := s.MigrateDown(ctx, topDownReviewVersion); err != nil {
		t.Fatal(err)
	}
	var removed bool
	err = s.pool.QueryRow(ctx, `SELECT to_regclass('factortrail.chart_practice_top_down_review') IS NULL
		AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'factortrail'
			AND table_name = 'chart_practice_top_down' AND column_name IN ('source', 'session_ref'))`).Scan(&removed)
	if err != nil || !removed {
		t.Fatalf("table and columns removed = %v, %v", removed, err)
	}
	if applied, err := s.applyOne(ctx, review); err != nil || !applied {
		t.Fatalf("reapply = %v, %v", applied, err)
	}
	if _, err := s.InsertAssistantTopDownPractice(ctx, validTopDownPracticeRow(), ""); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateDown(ctx, topDownReviewVersion); err == nil || !strings.Contains(err.Error(), "cannot be reversed") {
		t.Fatalf("down with an assistant row = %v", err)
	}
}
