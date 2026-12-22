package predictions

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// TradeJournalGradeValues is the closed answer to one assessment criterion.
var TradeJournalGradeValues = []string{"met", "not_met", "unknown"}

const (
	TradeJournalAuthorMax     = 64
	TradeJournalFindingsMax   = 2000
	TradeJournalNextActionMax = 300
)

// TradeJournalGrades grades the closed criteria of an assessment.
type TradeJournalGrades struct {
	PlanBeforeEntry string
	StopRespected   string
	RRAtLeast15     string
	WithHTFTrend    string
	GroundsCountOK  string
}

// TradeJournalAssessment is an assistant's reading of one entry version. It is
// append-only and never edits the entry. ID and CreatedAt are written by the
// store.
type TradeJournalAssessment struct {
	ID           int64
	EntryID      int64
	EntryVersion int
	OwnerEmail   string
	Author       string
	TradeJournalGrades
	Findings   string
	NextAction string
	CreatedAt  time.Time
}

// Validate applies every rule that does not need the database.
func (a TradeJournalAssessment) Validate() error {
	if err := validateTradeJournalOwner(a.OwnerEmail); err != nil {
		return err
	}
	if a.EntryID <= 0 {
		return invalid("entry_id must be positive")
	}
	if a.EntryVersion <= 0 {
		return invalid("entry_version must be positive")
	}
	for _, g := range []struct{ name, value string }{
		{"plan_before_entry", a.PlanBeforeEntry}, {"stop_respected", a.StopRespected},
		{"rr_at_least_1_5", a.RRAtLeast15}, {"with_htf_trend", a.WithHTFTrend},
		{"grounds_count_ok", a.GroundsCountOK},
	} {
		if !slices.Contains(TradeJournalGradeValues, g.value) {
			return invalid("%s must be met, not_met or unknown", g.name)
		}
	}
	for _, t := range []struct {
		name, value string
		max         int
	}{
		{"author", a.Author, TradeJournalAuthorMax},
		{"findings", a.Findings, TradeJournalFindingsMax},
		{"next_action", a.NextAction, TradeJournalNextActionMax},
	} {
		if strings.TrimSpace(t.value) == "" || utf8.RuneCountInString(t.value) > t.max || strings.ContainsRune(t.value, 0) {
			return invalid("%s is required and at most %d characters", t.name, t.max)
		}
	}
	return nil
}

const tradeJournalAssessmentColumns = `id, entry_id, entry_version, owner_email, author,
	plan_before_entry, stop_respected, rr_at_least_1_5, with_htf_trend, grounds_count_ok,
	findings, next_action, created_at`

func scanTradeJournalAssessment(r tradeJournalScanner) (TradeJournalAssessment, error) {
	var a TradeJournalAssessment
	err := r.Scan(&a.ID, &a.EntryID, &a.EntryVersion, &a.OwnerEmail, &a.Author,
		&a.PlanBeforeEntry, &a.StopRespected, &a.RRAtLeast15, &a.WithHTFTrend, &a.GroundsCountOK,
		&a.Findings, &a.NextAction, &a.CreatedAt)
	if err != nil {
		return TradeJournalAssessment{}, err
	}
	a.CreatedAt = a.CreatedAt.UTC()
	return a, nil
}

// InsertTradeJournalAssessment appends an assessment of an existing, not
// deleted entry of a.OwnerEmail. EntryVersion may be older than the current
// version but not newer. A missing entry is ErrTradeJournalNotFound.
func (s *Store) InsertTradeJournalAssessment(ctx context.Context, a TradeJournalAssessment) (TradeJournalAssessment, error) {
	if err := a.Validate(); err != nil {
		return TradeJournalAssessment{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return TradeJournalAssessment{}, mapError(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	// The entry's own lock, so a concurrent delete cannot slip in between the
	// check and the insert.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1::bigint)", journalLockBase+a.EntryID); err != nil {
		return TradeJournalAssessment{}, mapError(err)
	}
	current, err := latestTradeJournalTx(ctx, tx, a.OwnerEmail, a.EntryID)
	if err != nil {
		return TradeJournalAssessment{}, err
	}
	if current.Deleted {
		return TradeJournalAssessment{}, ErrTradeJournalNotFound
	}
	if a.EntryVersion > current.Version {
		return TradeJournalAssessment{}, invalid("entry_version %d does not exist; the current version is %d", a.EntryVersion, current.Version)
	}
	stored, err := scanTradeJournalAssessment(tx.QueryRow(ctx, `INSERT INTO factortrail.trade_journal_assessments
		(entry_id, entry_version, owner_email, author, plan_before_entry, stop_respected, rr_at_least_1_5,
		 with_htf_trend, grounds_count_ok, findings, next_action)
		VALUES ($1::bigint, $2::int, $3::text, $4::text, $5::text, $6::text, $7::text, $8::text, $9::text, $10::text, $11::text)
		RETURNING `+tradeJournalAssessmentColumns,
		a.EntryID, a.EntryVersion, current.OwnerEmail, a.Author, a.PlanBeforeEntry, a.StopRespected, a.RRAtLeast15,
		a.WithHTFTrend, a.GroundsCountOK, a.Findings, a.NextAction))
	if errors.Is(err, pgx.ErrNoRows) {
		return TradeJournalAssessment{}, ErrTradeJournalNotFound
	}
	if err != nil {
		return TradeJournalAssessment{}, mapError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return TradeJournalAssessment{}, mapError(err)
	}
	return stored, nil
}

// LatestTradeJournalAssessments returns the newest assessment of each of the
// owner's entries in entryIDs. An entry without one has no key.
func (s *Store) LatestTradeJournalAssessments(ctx context.Context, owner string, entryIDs []int64) (map[int64]TradeJournalAssessment, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	return latestTradeJournalAssessments(ctx, s.pool, owner, entryIDs)
}

func latestTradeJournalAssessments(ctx context.Context, q journalCycleReader, owner string, entryIDs []int64) (map[int64]TradeJournalAssessment, error) {
	out := map[int64]TradeJournalAssessment{}
	if len(entryIDs) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT DISTINCT ON (entry_id) `+tradeJournalAssessmentColumns+`
		FROM factortrail.trade_journal_assessments
		WHERE entry_id = ANY($1::bigint[])
		  AND `+journalOwnerExpr+` = translate($2::text, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
		ORDER BY entry_id, id DESC`, entryIDs, owner)
	if err != nil {
		return nil, mapError(err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (TradeJournalAssessment, error) {
		return scanTradeJournalAssessment(r)
	})
	if err != nil {
		return nil, mapError(err)
	}
	for _, a := range list {
		out[a.EntryID] = a
	}
	return out, nil
}

// TradeJournalDetail carries an entry even when reading its assessment fails.
type TradeJournalDetail struct {
	Entry           TradeJournalEntry
	Assessment      *TradeJournalAssessment
	AssessmentError error
}

// ReadTradeJournalDetail reads the entry and its latest assessment in one snapshot.
func (s *Store) ReadTradeJournalDetail(ctx context.Context, owner string, entryID int64) (TradeJournalDetail, error) {
	if entryID <= 0 {
		return TradeJournalDetail{}, ErrTradeJournalNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return TradeJournalDetail{}, mapError(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	entry, err := getTradeJournalEntry(ctx, tx, owner, entryID)
	if err != nil {
		return TradeJournalDetail{}, err
	}
	latest, err := latestTradeJournalAssessments(ctx, tx, owner, []int64{entryID})
	detail := TradeJournalDetail{Entry: entry, AssessmentError: err}
	if assessment, ok := latest[entryID]; ok {
		detail.Assessment = &assessment
	}
	return detail, nil
}

// ReadTradeJournalList reads the owner's journal in one snapshot. selectEntries
// picks which entries need assessments, after applying the caller's filters
// and paging to the entries and any requested non-entries.
func (s *Store) ReadTradeJournalList(ctx context.Context, owner string, includeNonEntries bool, selectEntries func([]TradeJournalEntry, []TradeJournalNonEntry) []int64) (map[int64]TradeJournalAssessment, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, mapError(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	entries, err := listTradeJournalEntries(ctx, tx, owner)
	if err != nil {
		return nil, err
	}
	var nonEntries []TradeJournalNonEntry
	if includeNonEntries {
		nonEntries, err = listTradeJournalNonEntries(ctx, tx, owner)
		if err != nil {
			return nil, err
		}
	}
	return latestTradeJournalAssessments(ctx, tx, owner, selectEntries(entries, nonEntries))
}
