package predictions

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

var TradeJournalNonEntryReasons = []string{"rule_kept_skip", "missed", "other"}

type TradeJournalNonEntry struct {
	ID           int64     `json:"id"`
	OwnerEmail   string    `json:"-"`
	Symbol       string    `json:"symbol"`
	TF           string    `json:"tf"`
	ConsideredAt time.Time `json:"considered_at"`
	SetupTags    []string  `json:"setup_tags"`
	Reason       string    `json:"reason"`
	Regime       string    `json:"regime"`
	Note         string    `json:"note"`
	SavedAt      time.Time `json:"saved_at"`
}

func TradeJournalNonEntryTimeframes() []string {
	return []string{"15m", "1h", "4h", "12h", "1d"}
}

func (e TradeJournalNonEntry) validate(ownerTags []string) error {
	if err := validateTradeJournalOwner(e.OwnerEmail); err != nil {
		return err
	}
	if strings.TrimSpace(e.Symbol) == "" || utf8.RuneCountInString(e.Symbol) > TradeJournalSymbolMax || strings.ContainsRune(e.Symbol, 0) ||
		e.ConsideredAt.IsZero() || !slices.Contains(TradeJournalNonEntryReasons, e.Reason) ||
		utf8.RuneCountInString(e.Note) > TradeJournalTextMax || strings.ContainsRune(e.Note, 0) {
		return invalid("invalid non-entry record")
	}
	if !slices.Contains(TradeJournalRegimes(), TradeJournalRegimeOrUnknown(e.Regime)) {
		return invalid("invalid journal regime")
	}
	if _, ok := chartTimeframes[e.TF]; !ok {
		return invalid("invalid non-entry timeframe")
	}
	return validateTradeJournalSetupTags(e.SetupTags, ownerTags)
}

const tradeJournalNonEntryColumns = "id, owner_email, symbol, tf, considered_at, setup_tags, reason, note, saved_at, regime"

func scanTradeJournalNonEntry(row tradeJournalScanner) (TradeJournalNonEntry, error) {
	var e TradeJournalNonEntry
	err := row.Scan(&e.ID, &e.OwnerEmail, &e.Symbol, &e.TF, &e.ConsideredAt, &e.SetupTags, &e.Reason, &e.Note, &e.SavedAt, &e.Regime)
	e.ConsideredAt, e.SavedAt = e.ConsideredAt.UTC(), e.SavedAt.UTC()
	return e, err
}

func (s *Store) AppendTradeJournalNonEntry(ctx context.Context, e TradeJournalNonEntry) (TradeJournalNonEntry, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var tags []string
	if len(e.SetupTags) > 0 {
		var err error
		tags, err = s.tradeJournalOwnerLabels(ctx, e.OwnerEmail)
		if err != nil {
			return TradeJournalNonEntry{}, err
		}
	}
	if err := e.validate(tags); err != nil {
		return TradeJournalNonEntry{}, err
	}
	stored, err := scanTradeJournalNonEntry(s.pool.QueryRow(ctx, `INSERT INTO factortrail.trade_journal_non_entries
		(owner_email, symbol, tf, considered_at, setup_tags, reason, note, regime)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING `+tradeJournalNonEntryColumns,
		e.OwnerEmail, e.Symbol, e.TF, e.ConsideredAt, append([]string{}, e.SetupTags...), e.Reason, e.Note, TradeJournalRegimeOrUnknown(e.Regime)))
	if err != nil {
		return TradeJournalNonEntry{}, mapError(err)
	}
	return stored, nil
}

// ListTradeJournalNonEntries returns the owner's candidates for process review,
// including rule-kept skips, in descending journal ID order.
func (s *Store) ListTradeJournalNonEntries(ctx context.Context, owner string) ([]TradeJournalNonEntry, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	return listTradeJournalNonEntries(ctx, s.pool, owner)
}

func listTradeJournalNonEntries(ctx context.Context, q journalCycleReader, owner string) ([]TradeJournalNonEntry, error) {
	rows, err := q.Query(ctx, `SELECT `+tradeJournalNonEntryColumns+`
		FROM factortrail.trade_journal_non_entries WHERE `+journalOwnerExpr+`
		= translate($1::text, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') ORDER BY id DESC`, owner)
	if err != nil {
		return nil, mapError(err)
	}
	result, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (TradeJournalNonEntry, error) {
		return scanTradeJournalNonEntry(row)
	})
	if err != nil {
		return nil, mapError(err)
	}
	return result, nil
}
