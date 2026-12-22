package boarddata

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The closed reasons of the get_bars read check (hk 9623).
const (
	ReadCheckConnect           = "connect"
	ReadCheckSchemaUsageDenied = "schema_usage_denied"
	ReadCheckSelectDenied      = "select_denied"
	ReadCheckMissingRelation   = "missing_relation"
)

const getBarsCheckTimeout = 3 * time.Second

// ReadCheckError names why the get_bars reads are not available. Relation is a
// fixed schema or relation name. The driver's error is dropped on purpose: it
// can carry the host, login and database of the DSN.
type ReadCheckError struct{ Reason, Relation string }

func (e *ReadCheckError) Error() string {
	if e.Relation == "" {
		return "get_bars read check failed: " + e.Reason
	}
	return "get_bars read check failed: " + e.Reason + " (" + e.Relation + ")"
}

// getBarsProbes lists every relation the get_bars queries read with every
// column they name, filters and joins included. Exact columns matter both ways:
// the reader's grant on crypto_instruments is by column, so SELECT * would be
// refused, and a narrower probe would pass without a column a query needs.
type barReadProbe struct{ relation, columns string }

var upbitGetBarsProbes = []barReadProbe{
	{"public.crypto_candles_1d", "instrument_id, time, open, high, low, close, base_volume, source, is_closed"},
	{"public.crypto_instruments", "id, venue, venue_symbol"},
	{"public.crypto_candles_1m", "instrument_id, time, source, open, high, low, close, base_volume, source_event_at, is_closed"},
	{"public.upbit_minute_collection_coverage", "market, covered_from, covered_until, completed_at"},
}

var getBarsProbes = slices.Concat([]barReadProbe{
	{"public.kr_candles_1d", "symbol, time, venue, open, high, low, close, volume, source"},
	{"public.us_candles_1d", "symbol, time, exchange, open, high, low, close, volume, source"},
	{"public.kr_candles_1m_evidence", "symbol, time, venue, session_segment, source, open, high, low, close, volume, value, retrieved_at, batch_id"},
	{"research.kr_auction_minute_revisions", "time_utc, symbol, venue, open, high, low, close, volume, value, revised_at"},
	{"public.us_candles_1m_evidence", "symbol, time, exchange, session_segment, source, open, high, low, close, volume, value, retrieved_at, batch_id"},
}, upbitGetBarsProbes)

// CheckGetBarsReads proves, within 3 s, that the login can run every read of
// get_bars: schema USAGE and one zero-row SELECT per relation. A failure is a
// *ReadCheckError.
func (p *Postgres) CheckGetBarsReads(ctx context.Context) error {
	return p.withBarReadCheck(ctx, checkGetBarsReads)
}

// CheckUpbitGetBarsReads checks the exact columns used by Upbit consumers.
func (p *Postgres) CheckUpbitGetBarsReads(ctx context.Context) error {
	return p.withBarReadCheck(ctx, func(ctx context.Context, queryRow barProbeQueryRow, exec barProbeExec) error {
		return checkBarReads(ctx, queryRow, exec, []string{"public"}, upbitGetBarsProbes)
	})
}

type barProbeQueryRow = func(context.Context, string, ...any) pgx.Row
type barProbeExec = func(context.Context, string, ...any) (pgconn.CommandTag, error)

func (p *Postgres) withBarReadCheck(ctx context.Context, check func(context.Context, barProbeQueryRow, barProbeExec) error) error {
	ctx, cancel := context.WithTimeout(ctx, getBarsCheckTimeout)
	defer cancel()
	conn, err := p.probePool.Acquire(ctx)
	if err != nil {
		return &ReadCheckError{Reason: ReadCheckConnect}
	}
	defer conn.Release()
	return check(ctx, conn.QueryRow, conn.Exec)
}

func checkGetBarsReads(ctx context.Context, queryRow func(context.Context, string, ...any) pgx.Row, exec func(context.Context, string, ...any) (pgconn.CommandTag, error)) error {
	return checkBarReads(ctx, queryRow, exec, []string{"public", "research"}, getBarsProbes)
}

func checkBarReads(ctx context.Context, queryRow func(context.Context, string, ...any) pgx.Row, exec func(context.Context, string, ...any) (pgconn.CommandTag, error), schemas []string, probes []barReadProbe) error {
	for _, schema := range schemas {
		var usage bool
		if err := queryRow(ctx, "SELECT pg_catalog.has_schema_privilege('"+schema+"', 'USAGE')").Scan(&usage); err != nil {
			return &ReadCheckError{Reason: readCheckReason(err), Relation: schema}
		}
		if !usage {
			return &ReadCheckError{Reason: ReadCheckSchemaUsageDenied, Relation: schema}
		}
	}
	for _, probe := range probes {
		if _, err := exec(ctx, "SELECT "+probe.columns+" FROM "+probe.relation+" LIMIT 0"); err != nil {
			return &ReadCheckError{Reason: readCheckReason(err), Relation: probe.relation}
		}
	}
	return nil
}

// readCheckReason puts a failed probe into the closed set. Anything that is not
// a privilege or a missing object (timeout, lost connection, an unexpected
// SQLSTATE) means the database could not be asked: connect.
func readCheckReason(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "42501": // insufficient_privilege
			return ReadCheckSelectDenied
		case "42P01", "3F000", "42703": // undefined table, schema or column
			return ReadCheckMissingRelation
		}
	}
	return ReadCheckConnect
}
