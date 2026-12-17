package predictions

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/mgh3326/factortrail/internal/auth"
)

const TradeJournalCycleSize = 10

// TradeJournalCycle contains the current rule draft and the closed cycles.
type TradeJournalCycle struct {
	Revision int64
	Rules    []string
	Past     []TradeJournalCycleClose
}

type TradeJournalCycleClose struct {
	EntryIDs []int64
	Rules    []string
	Met      []bool
	Summary  string
	ClosedAt time.Time
}

type TradeJournalCycleAction struct {
	Revision int64
	Rules    []string
	EntryIDs []int64
	Met      []bool
	Summary  string
	Close    bool
}

func (cycle TradeJournalCycle) PendingEntries(entries []TradeJournalEntry) []int64 {
	used := make(map[int64]bool)
	for _, closed := range cycle.Past {
		for _, id := range closed.EntryIDs {
			used[id] = true
		}
	}
	var ids []int64
	for _, entry := range entries {
		if entry.Deleted || used[entry.EntryID] {
			continue
		}
		if strings.TrimSpace(entry.EntryReason) != "" || strings.TrimSpace(entry.ExitReason) != "" || strings.TrimSpace(entry.Lesson) != "" {
			ids = append(ids, entry.EntryID)
		}
	}
	slices.Sort(ids)
	return ids[:min(len(ids), TradeJournalCycleSize)]
}

type journalCycleReader interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func readTradeJournalCycle(ctx context.Context, q journalCycleReader, owner string) (TradeJournalCycle, error) {
	rows, err := q.Query(ctx, `SELECT id, rules, entry_ids, met, summary, saved_at
		FROM factortrail.trade_journal_cycles
		WHERE owner_email = $1 AND (entry_ids IS NOT NULL OR id = (
			SELECT max(id) FROM factortrail.trade_journal_cycles WHERE owner_email = $1
		))
		ORDER BY id DESC`, owner)
	if err != nil {
		return TradeJournalCycle{}, mapError(err)
	}
	defer rows.Close()
	var cycle TradeJournalCycle
	for rows.Next() {
		var id int64
		var closed TradeJournalCycleClose
		if err := rows.Scan(&id, &closed.Rules, &closed.EntryIDs, &closed.Met, &closed.Summary, &closed.ClosedAt); err != nil {
			return TradeJournalCycle{}, mapError(err)
		}
		if cycle.Revision == 0 {
			cycle.Revision = id
			if closed.EntryIDs == nil {
				cycle.Rules = closed.Rules
			}
		}
		if closed.EntryIDs != nil {
			cycle.Past = append(cycle.Past, closed)
		}
	}
	if err := rows.Err(); err != nil {
		return TradeJournalCycle{}, mapError(err)
	}
	return cycle, nil
}

func (s *Store) ReadTradeJournalCycle(ctx context.Context, owner string) (TradeJournalCycle, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	return readTradeJournalCycle(ctx, s.pool, auth.PrincipalKey(owner))
}

func journalCycleLine(s string, limit int) bool {
	return strings.TrimSpace(s) != "" && !strings.ContainsAny(s, "\r\n\x00") && utf8.RuneCountInString(s) <= limit
}

func validateTradeJournalCycle(cycle TradeJournalCycle, action TradeJournalCycleAction) error {
	if action.Revision != cycle.Revision {
		return ErrTradeJournalConflict
	}
	if action.Close {
		if len(action.EntryIDs) != TradeJournalCycleSize || len(action.Met) != len(cycle.Rules) || !journalCycleLine(action.Summary, 500) {
			return ErrInvalid
		}
		return nil
	}
	if len(action.Rules) > 3 {
		return ErrInvalid
	}
	for _, rule := range action.Rules {
		if !journalCycleLine(rule, 250) {
			return ErrInvalid
		}
	}
	return nil
}

func (s *Store) AppendTradeJournalCycle(ctx context.Context, owner string, action TradeJournalCycleAction) error {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	owner = auth.PrincipalKey(owner)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return mapError(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1718895477,hashtext($1))`, owner); err != nil {
		return mapError(err)
	}
	cycle, err := readTradeJournalCycle(ctx, tx, owner)
	if err != nil {
		return err
	}
	if err := validateTradeJournalCycle(cycle, action); err != nil {
		return err
	}
	rules := action.Rules
	var ids []int64
	var met []bool
	var summary string
	if action.Close {
		entries, err := listTradeJournalEntries(ctx, tx, owner)
		if err != nil {
			return err
		}
		ids = cycle.PendingEntries(entries)
		if !slices.Equal(ids, action.EntryIDs) {
			return ErrTradeJournalConflict
		}
		rules, met, summary = cycle.Rules, action.Met, action.Summary
		if met == nil {
			met = []bool{}
		}
	}
	if rules == nil {
		rules = []string{}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO factortrail.trade_journal_cycles
		(owner_email,rules,entry_ids,met,summary) VALUES ($1,$2,$3,$4,$5)`, owner, rules, ids, met, summary); err != nil {
		return mapError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return mapError(err)
	}
	return nil
}
