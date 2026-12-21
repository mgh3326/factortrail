package boarddata

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mgh3326/factortrail/internal/criterionresults"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// FixtureOrder is one synthetic review.mock_strategy_orders row.
type FixtureOrder = mockOrder

// FixtureJournal is a synthetic mock journal behind a fake pgx.Tx, so the
// reader runs its own queries' scanning, episode build and rendering.
type FixtureJournal struct {
	Orders []*FixtureOrder
	// Fail makes every journal query fail.
	Fail bool
	// Reads counts the read transactions.
	Reads int
}

// MockReads is what *Postgres serves for mock evidence.
type MockReads interface {
	criterionresults.DirectSource
	MockExperiments(context.Context, *autotrader.MockExperimentsParams) (autotrader.Result, error)
}

// Reader is the at_mock reader over the fixture.
func (j *FixtureJournal) Reader() MockReads {
	return mockStore{read: func(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
		j.Reads++
		return fn(ctx, fixtureTx{journal: j})
	}}
}

type fixtureTx struct {
	pgx.Tx
	journal *FixtureJournal
}

func (t fixtureTx) Begin(context.Context) (pgx.Tx, error) { return t, nil }
func (fixtureTx) Commit(context.Context) error            { return nil }
func (fixtureTx) Rollback(context.Context) error          { return nil }

var groupFilter = regexp.MustCompile(`\(o\.strategy_id = \$(\d+) AND o\.venue = \$(\d+)\)`)

func (t fixtureTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	if t.journal.Fail {
		return nil, errors.New("fixture: journal unavailable")
	}
	if strings.Contains(sql, "zone_ladder_mock_candidates c") {
		return &fixtureRows{}, nil
	}
	orders := slices.Clone(t.journal.Orders)
	arg := func(n string) string { i, _ := strconv.Atoi(n); return args[i-1].(string) }
	if groups := groupFilter.FindAllStringSubmatch(sql, -1); groups != nil {
		orders = slices.DeleteFunc(orders, func(o *mockOrder) bool {
			return !slices.ContainsFunc(groups, func(g []string) bool { return o.StrategyID == arg(g[1]) && o.Venue == arg(g[2]) })
		})
	} else if strings.Contains(sql, "o.strategy_id = $1") {
		orders = slices.DeleteFunc(orders, func(o *mockOrder) bool { return o.StrategyID != arg("1") })
	}
	if strings.Contains(sql, "GROUP BY o.strategy_id, o.venue") {
		return headerRows(orders), nil
	}
	// The LIMIT of the capped reads.
	if _, limit, ok := strings.Cut(sql, " LIMIT "); ok {
		if n, err := strconv.Atoi(limit); err == nil && len(orders) > n {
			orders = orders[:n]
		}
	}
	rows := &fixtureRows{}
	for _, o := range orders {
		var meta *string
		if o.Meta != nil {
			encoded, err := json.Marshal(o.Meta)
			if err != nil {
				return nil, err
			}
			s := string(encoded)
			meta = &s
		}
		rows.values = append(rows.values, []any{o.ID, o.StrategyID, o.Venue, o.AccountRef, o.EpisodeID,
			o.Symbol, o.Side, o.Qty, o.Notional, o.ClientOrderID, o.BrokerOrderID, o.Status,
			o.OpenedAt, o.ClosedAt, o.EntryPrice, o.ExitPrice, o.RealizedPnL, meta})
	}
	return rows, nil
}

func headerRows(orders []*mockOrder) *fixtureRows {
	groups := map[[2]string][]*mockOrder{}
	for _, o := range orders {
		key := [2]string{o.StrategyID, o.Venue}
		groups[key] = append(groups[key], o)
	}
	keys := make([][2]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b [2]string) int { return slices.Compare(a[:], b[:]) })
	rows := &fixtureRows{}
	for _, k := range keys {
		var planned, sent, filled, uncertain int64
		var last *time.Time
		for _, o := range groups[k] {
			planned++
			switch o.Status {
			case "planned", "rejected":
			default:
				sent++
			}
			switch o.Status {
			case "filled", "partially_filled", "closed":
				filled++
			case "sending", "uncertain":
				uncertain++
			}
			last = latestTime(last, o.OpenedAt, o.ClosedAt)
		}
		rows.values = append(rows.values, []any{k[0], k[1], planned, sent, filled, uncertain, last})
	}
	return rows
}

type fixtureRows struct {
	pgx.Rows
	values [][]any
	at     int
}

func (r *fixtureRows) Next() bool { r.at++; return r.at <= len(r.values) }
func (*fixtureRows) Err() error   { return nil }
func (*fixtureRows) Close()       {}

func (r *fixtureRows) Scan(dest ...any) error {
	row := r.values[r.at-1]
	if len(row) != len(dest) {
		return errors.New("fixture: column count differs from the query")
	}
	for i, value := range row {
		switch d := dest[i].(type) {
		case *int64:
			*d = value.(int64)
		case *string:
			*d = value.(string)
		case *bool:
			*d = value.(bool)
		case *pgtype.Text:
			if s := value.(*string); s != nil {
				*d = pgtype.Text{String: *s, Valid: true}
			}
		case *pgtype.Timestamptz:
			if at := value.(*time.Time); at != nil {
				*d = pgtype.Timestamptz{Time: *at, Valid: true}
			}
		default:
			return errors.New("fixture: unsupported column type")
		}
	}
	return nil
}
