package predictions

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Where a top_down practice row was saved from. The database gives 'board' to
// every row that does not name a source.
const (
	TopDownSourceBoard     = "board"
	TopDownSourceAssistant = "assistant"
)

const (
	MaxSessionRef = 64
	MaxLesson     = 1000
)

// SessionRefPattern is the syntax of a session_ref.
const SessionRefPattern = `^[A-Za-z0-9_.:-]{0,64}$`

var sessionRefRE = regexp.MustCompile(SessionRefPattern)

// TopDownStopReasons is the closed list of a review's stop_reason.
var TopDownStopReasons = []string{
	"grounds_broken", "stop_too_tight", "against_htf_trend", "entered_early", "volatility", "other",
}

// ErrNoPractice means the owner has no top_down practice row with that id.
var ErrNoPractice = errors.New("no such practice")

// TopDownRecord is a stored practice row with where it came from.
type TopDownRecord struct {
	TopDownPracticeRow
	Source, SessionRef string
}

// TopDownFilter selects one owner's practice records. Empty fields match all;
// From is inclusive and To exclusive, both on saved_at.
type TopDownFilter struct {
	Owner, Market, Symbol, SessionRef string
	From, To                          *time.Time
	Limit                             int
}

// TopDownReview is one review of a practice row. Reviews are never changed; a
// correction is a new row and the newest one counts.
type TopDownReview struct {
	ID, PracticeID     int64
	StopReason, Lesson string
	ReentryEvidence    []string
	SavedAt            time.Time
}

// Validate checks the fields of a review on their own.
func (r TopDownReview) Validate() error {
	if r.PracticeID < 1 {
		return fmt.Errorf("%w: practice_id is a positive id", ErrInvalid)
	}
	if !slices.Contains(TopDownStopReasons, r.StopReason) {
		return fmt.Errorf("%w: stop_reason is not one of the listed reasons", ErrInvalid)
	}
	if n := utf8.RuneCountInString(r.Lesson); !utf8.ValidString(r.Lesson) || n < 1 || n > MaxLesson {
		return fmt.Errorf("%w: lesson is 1 to %d characters", ErrInvalid, MaxLesson)
	}
	seen := map[string]bool{}
	for _, key := range r.ReentryEvidence {
		if !slices.Contains(TopDownEvidenceKeys, key) || seen[key] {
			return fmt.Errorf("%w: reentry_evidence holds distinct listed grounds", ErrInvalid)
		}
		seen[key] = true
	}
	return nil
}

// CheckNewGround refuses a re-entry that names no ground the practice did not
// already have.
func (r TopDownReview) CheckNewGround(original []string) error {
	if len(r.ReentryEvidence) == 0 || slices.ContainsFunc(r.ReentryEvidence, func(key string) bool {
		return !slices.Contains(original, key)
	}) {
		return nil
	}
	return fmt.Errorf("%w: reentry_evidence needs a ground the practice did not have", ErrInvalid)
}

// ValidSessionRef reports whether ref can be stored.
func ValidSessionRef(ref string) bool { return sessionRefRE.MatchString(ref) }

var topDownRecordColumns = topDownPracticeColumns + `, source, session_ref`

func collectTopDownRecord(r pgx.CollectableRow) (rec TopDownRecord, err error) {
	err = r.Scan(&rec.ID, &rec.Market, &rec.Symbol, &rec.HTF, &rec.HTFTrend, &rec.ZoneTF, &rec.TriggerTF,
		&rec.ZoneStartAt, &rec.ZoneEndAt, &rec.ZoneTop, &rec.ZoneBottom, &rec.TriggerAt,
		&rec.Direction, &rec.Entry, &rec.Stop, &rec.Target, &rec.Target2,
		&rec.Deadline, &rec.Evidence, &rec.EvidenceOther, &rec.Note, &rec.OwnerEmail, &rec.SavedAt,
		&rec.Platform, &rec.Criterion.Key, &rec.Criterion.Version,
		&rec.Source, &rec.SessionRef)
	return rec, err
}

// InsertAssistantTopDownPractice stores a row saved through the assistant tool
// and returns it as stored.
func (s *Store) InsertAssistantTopDownPractice(ctx context.Context, row TopDownPracticeRow, sessionRef string) (TopDownRecord, error) {
	if !ValidSessionRef(sessionRef) {
		return TopDownRecord{}, fmt.Errorf("%w: session_ref is at most 64 characters of A-Z a-z 0-9 _ . : -", ErrInvalid)
	}
	if err := row.Criterion.Validate(); err != nil {
		return TopDownRecord{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	columns, values := "", ""
	args := []any{
		row.Market, row.Symbol, row.HTF, row.HTFTrend, row.ZoneTF, row.TriggerTF, row.ZoneStartAt, row.ZoneEndAt,
		row.ZoneTop, row.ZoneBottom, row.TriggerAt, row.Direction, row.Entry, row.Stop, row.Target, row.Target2,
		row.Deadline, row.Evidence, row.EvidenceOther, row.Note, row.OwnerEmail, TopDownSourceAssistant, sessionRef,
	}
	if row.Platform != nil {
		columns, values = ", platform", ", $24"
		args = append(args, row.Platform)
	}
	refNames, refValues, refArgs := row.Criterion.columns(len(args))
	columns, values, args = columns+refNames, values+refValues, append(args, refArgs...)
	rows, err := s.pool.Query(ctx, `INSERT INTO factortrail.chart_practice_top_down
		(market, symbol, htf, htf_trend, zone_tf, trigger_tf, zone_start_at, zone_end_at,
		 zone_top, zone_bottom, trigger_at, direction, entry, stop, target, target2,
		 deadline, evidence, evidence_other, note, owner_email, source, session_ref`+columns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8,
		        $9::text::numeric, $10::text::numeric, $11, $12,
		        $13::text::numeric, $14::text::numeric, $15::text::numeric, NULLIF($16, '')::text::numeric,
		        $17, $18, $19, $20, $21, $22, $23`+values+`)
		RETURNING `+topDownRecordColumns, args...)
	if err != nil {
		return TopDownRecord{}, mapError(err)
	}
	rec, err := pgx.CollectExactlyOneRow(rows, collectTopDownRecord)
	if err != nil {
		return TopDownRecord{}, mapError(err)
	}
	return rec, nil
}

// ListTopDownRecords returns the owner's practice records, newest first.
func (s *Store) ListTopDownRecords(ctx context.Context, f TopDownFilter) ([]TopDownRecord, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT `+topDownRecordColumns+`
		FROM factortrail.chart_practice_top_down
		WHERE translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1
		  AND ($2 = '' OR market = $2) AND ($3 = '' OR symbol = $3) AND ($4 = '' OR session_ref = $4)
		  AND ($5::timestamptz IS NULL OR saved_at >= $5) AND ($6::timestamptz IS NULL OR saved_at < $6)
		ORDER BY id DESC LIMIT $7`, f.Owner, f.Market, f.Symbol, f.SessionRef, f.From, f.To, f.Limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, collectTopDownRecord)
}

const topDownReviewColumns = `id, practice_id, stop_reason, lesson, reentry_evidence, saved_at`

func collectTopDownReview(r pgx.CollectableRow) (review TopDownReview, err error) {
	err = r.Scan(&review.ID, &review.PracticeID, &review.StopReason, &review.Lesson, &review.ReentryEvidence, &review.SavedAt)
	return review, err
}

// InsertTopDownReview appends a review of one of the owner's practice rows.
func (s *Store) InsertTopDownReview(ctx context.Context, owner string, review TopDownReview) (TopDownReview, error) {
	if err := review.Validate(); err != nil {
		return TopDownReview{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var original []string
	// Practice rows are append-only, so what is read here still holds at insert.
	err := s.pool.QueryRow(ctx, `SELECT evidence FROM factortrail.chart_practice_top_down
		WHERE id = $1 AND translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $2`,
		review.PracticeID, owner).Scan(&original)
	if errors.Is(err, pgx.ErrNoRows) {
		return TopDownReview{}, ErrNoPractice
	}
	if err != nil {
		return TopDownReview{}, err
	}
	if err := review.CheckNewGround(original); err != nil {
		return TopDownReview{}, err
	}
	reentry := review.ReentryEvidence
	if reentry == nil {
		reentry = []string{}
	}
	rows, err := s.pool.Query(ctx, `INSERT INTO factortrail.chart_practice_top_down_review
		(practice_id, stop_reason, lesson, reentry_evidence)
		VALUES ($1, $2, $3, $4) RETURNING `+topDownReviewColumns,
		review.PracticeID, review.StopReason, review.Lesson, reentry)
	if err != nil {
		return TopDownReview{}, mapError(err)
	}
	stored, err := pgx.CollectExactlyOneRow(rows, collectTopDownReview)
	if err != nil {
		return TopDownReview{}, mapError(err)
	}
	return stored, nil
}

// LatestTopDownReviews returns the newest review of each practice id that has
// one. The caller passes ids of rows it may read.
func (s *Store) LatestTopDownReviews(ctx context.Context, practiceIDs []int64) (map[int64]TopDownReview, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (practice_id) `+topDownReviewColumns+`
		FROM factortrail.chart_practice_top_down_review
		WHERE practice_id = ANY($1) ORDER BY practice_id, id DESC`, practiceIDs)
	if err != nil {
		return nil, err
	}
	reviews, err := pgx.CollectRows(rows, collectTopDownReview)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]TopDownReview, len(reviews))
	for _, review := range reviews {
		out[review.PracticeID] = review
	}
	return out, nil
}
