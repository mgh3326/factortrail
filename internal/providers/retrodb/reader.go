package retrodb

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// Reader is the read-only PostgreSQL reader for the two mock retro/v1
// operations. It is safe for concurrent use.
type Reader struct {
	pool *pgxpool.Pool
}

// Open validates the DSN and creates a bounded read-only pool.
func Open(ctx context.Context, dsn string) (*Reader, error) {
	cfg, err := postgresConfig(dsn)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("retro PostgreSQL pool could not be created")
	}
	return &Reader{pool: pool}, nil
}

func postgresConfig(dsn string) (*pgxpool.Config, error) {
	invalid := errors.New("FACTORTRAIL_RETRO_POSTGRES_DSN must be a PostgreSQL URL with an explicit user, host and database")
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") ||
		u.Hostname() == "" || u.User == nil || u.User.Username() == "" ||
		strings.Trim(u.Path, "/") == "" || u.Fragment != "" {
		return nil, invalid
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, invalid
	}
	for key := range query {
		switch key {
		case "sslmode", "sslrootcert", "sslcert", "sslkey":
		default:
			return nil, invalid
		}
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, invalid
	}
	cfg.ConnConfig.RuntimeParams = map[string]string{
		"default_transaction_read_only": "on",
		"statement_timeout":             fmt.Sprintf("%d", statementTimeout.Milliseconds()),
		"search_path":                   "pg_catalog",
	}
	cfg.ConnConfig.ConnectTimeout = readTimeout
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	cfg.MaxConns = 4
	cfg.MinConns = 0
	cfg.MinIdleConns = 0
	return cfg, nil
}

func (r *Reader) Close() {
	if r != nil && r.pool != nil {
		r.pool.Close()
	}
}

func (r *Reader) begin(ctx context.Context) (pgx.Tx, context.Context, context.CancelFunc, error) {
	c, cancel := context.WithTimeout(ctx, readTimeout)
	tx, err := r.pool.BeginTx(c, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		cancel()
		return nil, nil, nil, err
	}
	return tx, c, cancel, nil
}

func rootCallError(err error) *autotrader.CallError {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "57014" {
		return &autotrader.CallError{Code: autotrader.ErrorCodeTimeout}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &autotrader.CallError{Code: autotrader.ErrorCodeTimeout}
	}
	return &autotrader.CallError{Code: autotrader.ErrorCodeUpstreamUnavailable}
}

func sourceErrorReason(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "57014" {
		return reasonUnavailable
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return reasonUnavailable
	}
	return reasonUpstreamError
}

func withSavepoint[T any](ctx context.Context, tx pgx.Tx, fn func(pgx.Tx) (T, error)) (T, error) {
	var zero T
	sp, err := tx.Begin(ctx)
	if err != nil {
		return zero, err
	}
	value, err := fn(sp)
	if err != nil {
		_ = sp.Rollback(ctx)
		return zero, err
	}
	if err := sp.Commit(ctx); err != nil {
		return zero, err
	}
	return value, nil
}

const orderColumns = `o.id, o.strategy_id, o.venue, o.account_ref, o.episode_id,
o.symbol, o.side, o.qty::text, o.notional::text, o.client_order_id,
o.broker_order_id, o.status, o.opened_at, o.closed_at,
o.entry_price::text, o.exit_price::text, o.realized_pnl::text, o.meta::text`

func readOrders(ctx context.Context, tx pgx.Tx, strategy, venue *string, capped bool) ([]*mockOrder, error) {
	var where []string
	var args []any
	if strategy != nil {
		args = append(args, *strategy)
		where = append(where, fmt.Sprintf("o.strategy_id = $%d", len(args)))
	}
	if venue != nil {
		args = append(args, *venue)
		where = append(where, fmt.Sprintf("o.venue = $%d", len(args)))
	}
	query := `SELECT ` + orderColumns + ` FROM review.mock_strategy_orders o`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, ` AND `)
	}
	query += ` ORDER BY o.id`
	if capped {
		query += fmt.Sprintf(` LIMIT %d`, maxSourceRows+1)
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*mockOrder
	for rows.Next() {
		o := &mockOrder{}
		var qty, notional, broker, entryPrice, exitPrice, realized, metaText pgtype.Text
		var opened, closed pgtype.Timestamptz
		if err := rows.Scan(
			&o.ID, &o.StrategyID, &o.Venue, &o.AccountRef, &o.EpisodeID,
			&o.Symbol, &o.Side, &qty, &notional, &o.ClientOrderID,
			&broker, &o.Status, &opened, &closed,
			&entryPrice, &exitPrice, &realized, &metaText,
		); err != nil {
			return nil, err
		}
		if qty.Valid {
			v := qty.String
			o.Qty = &v
		}
		if notional.Valid {
			v := notional.String
			o.Notional = &v
		}
		if broker.Valid {
			v := broker.String
			o.BrokerOrderID = &v
		}
		if opened.Valid && opened.InfinityModifier == pgtype.Finite {
			t := opened.Time.UTC()
			o.OpenedAt = &t
		}
		if closed.Valid && closed.InfinityModifier == pgtype.Finite {
			t := closed.Time.UTC()
			o.ClosedAt = &t
		}
		if entryPrice.Valid {
			v := entryPrice.String
			o.EntryPrice = &v
		}
		if exitPrice.Valid {
			v := exitPrice.String
			o.ExitPrice = &v
		}
		if realized.Valid {
			v := realized.String
			o.RealizedPnL = &v
		}
		if metaText.Valid {
			o.Meta = decodeJSONMap(metaText.String)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func readCandidates(ctx context.Context, tx pgx.Tx, capped bool, onlyReferenced bool) ([]*zoneCandidate, error) {
	query := `SELECT c.account_ref, c.candidate_key, c.symbol, c.active, c.payload::text
FROM review.zone_ladder_mock_candidates c`
	if onlyReferenced {
		query += ` WHERE EXISTS (
  SELECT 1 FROM review.mock_strategy_orders o
  WHERE o.strategy_id = '` + zoneStrategy + `' AND o.venue = '` + zoneVenue + `'
    AND o.account_ref = c.account_ref AND o.episode_id = c.candidate_key)`
	}
	query += ` ORDER BY c.account_ref, c.candidate_key`
	if capped {
		query += fmt.Sprintf(` LIMIT %d`, maxSourceRows+1)
	}
	rows, err := tx.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*zoneCandidate
	for rows.Next() {
		c := &zoneCandidate{}
		var payloadText pgtype.Text
		if err := rows.Scan(&c.AccountRef, &c.CandidateKey, &c.Symbol, &c.Active, &payloadText); err != nil {
			return nil, err
		}
		if payloadText.Valid {
			c.Payload = decodeJSONMap(payloadText.String)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Reader) loadRoundTrips(ctx context.Context, strategy, venue *string) (*snapshot, *autotrader.CallError) {
	candidatesAllowed := (strategy == nil || *strategy == zoneStrategy) &&
		(venue == nil || *venue == zoneVenue)
	tx, c, cancel, err := r.begin(ctx)
	if err != nil {
		return nil, rootCallError(err)
	}
	defer cancel()
	defer tx.Rollback(c)

	snap := &snapshot{ordersOK: true, candidatesOK: true}
	orders, err := withSavepoint(c, tx, func(sp pgx.Tx) ([]*mockOrder, error) {
		return readOrders(c, sp, strategy, venue, true)
	})
	if err != nil {
		snap.ordersOK = false
		snap.ordersReason = sourceErrorReason(err)
	} else if len(orders) > maxSourceRows {
		snap.ordersCap = true
	} else {
		snap.orders = orders
	}
	if candidatesAllowed {
		snap.candQueried = true
		cands, err := withSavepoint(c, tx, func(sp pgx.Tx) ([]*zoneCandidate, error) {
			return readCandidates(c, sp, true, false)
		})
		if err != nil {
			snap.candidatesOK = false
			snap.candReason = sourceErrorReason(err)
		} else if len(cands) > maxSourceRows {
			snap.candCap = true
		} else {
			snap.candidates = cands
		}
	}
	return snap, nil
}

func (r *Reader) loadExperiments(ctx context.Context, strategy *string) (*snapshot, *autotrader.CallError) {
	tx, c, cancel, err := r.begin(ctx)
	if err != nil {
		return nil, rootCallError(err)
	}
	defer cancel()
	defer tx.Rollback(c)

	snap := &snapshot{ordersOK: true, candidatesOK: true}
	orders, err := withSavepoint(c, tx, func(sp pgx.Tx) ([]*mockOrder, error) {
		return readOrders(c, sp, strategy, nil, false)
	})
	if err != nil {
		snap.ordersOK = false
		snap.ordersReason = sourceErrorReason(err)
		return snap, nil
	}
	snap.orders = orders
	hasZone := false
	for _, o := range orders {
		if isZoneRow(o) {
			hasZone = true
			break
		}
	}
	if hasZone {
		snap.candQueried = true
		cands, err := withSavepoint(c, tx, func(sp pgx.Tx) ([]*zoneCandidate, error) {
			return readCandidates(c, sp, false, true)
		})
		if err != nil {
			snap.candidatesOK = false
			snap.candReason = sourceErrorReason(err)
		} else {
			snap.candidates = cands
		}
	}
	return snap, nil
}

// MockRoundTrips serves GET /trading/api/retro/v1/mock_round_trips.
func (r *Reader) MockRoundTrips(ctx context.Context, params *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
	if params == nil {
		params = &autotrader.MockRoundTripsParams{}
	}
	limit, callErr := checkLimit(params.Limit)
	if callErr != nil {
		return nil, callErr
	}
	strategy, callErr := checkStrategyID(params.StrategyId)
	if callErr != nil {
		return nil, callErr
	}
	venue, callErr := checkVenue(params.Venue)
	if callErr != nil {
		return nil, callErr
	}
	digest := paramsDigest("mock_round_trips", map[string]*string{
		"strategy_id": strategy,
		"venue":       venue,
	})
	offset, callErr := decodeCursor(params.Cursor, digest)
	if callErr != nil {
		return nil, callErr
	}
	snap, callErr := r.loadRoundTrips(ctx, strategy, venue)
	if callErr != nil {
		return nil, callErr
	}
	return renderRoundTrips(snap, limit, params.Cursor, offset, digest, time.Now().UTC()), nil
}

// MockExperiments serves GET /trading/api/retro/v1/mock_experiments.
func (r *Reader) MockExperiments(ctx context.Context, params *autotrader.MockExperimentsParams) (autotrader.Result, error) {
	if params == nil {
		params = &autotrader.MockExperimentsParams{}
	}
	limit, callErr := checkLimit(params.Limit)
	if callErr != nil {
		return nil, callErr
	}
	strategy, callErr := checkStrategyID(params.StrategyId)
	if callErr != nil {
		return nil, callErr
	}
	digest := paramsDigest("mock_experiments", map[string]*string{"strategy_id": strategy})
	offset, callErr := decodeCursor(params.Cursor, digest)
	if callErr != nil {
		return nil, callErr
	}
	snap, callErr := r.loadExperiments(ctx, strategy)
	if callErr != nil {
		return nil, callErr
	}
	return renderExperiments(snap, limit, params.Cursor, offset, digest, time.Now().UTC()), nil
}

func renderRoundTrips(snap *snapshot, limit int, cursor *string, offset int, digest string, asOf time.Time) autotrader.Result {
	sources := newUnknowns()
	if !snap.ordersOK {
		sources.note("source.mock_strategy_orders", snap.ordersReason)
		return buildPage(asOf, nil, nil, nil, limit, cursor, digest, offset, sources)
	}
	if snap.ordersCap {
		sources.note("source.mock_strategy_orders", reasonUnavailable)
		return buildPage(asOf, nil, nil, nil, limit, cursor, digest, offset, sources)
	}
	if snap.candQueried && snap.candCap {
		sources.note("source.zone_ladder_mock_candidates", reasonUnavailable)
		return buildPage(asOf, nil, nil, nil, limit, cursor, digest, offset, sources)
	}
	if snap.candQueried && !snap.candidatesOK {
		sources.note("source.zone_ladder_mock_candidates", snap.candReason)
	}
	episodes := buildEpisodes(snap)
	var total *int
	if !snap.candQueried || snap.candidatesOK {
		n := len(episodes)
		total = &n
	}
	return buildPage(asOf, latestDataTime(snap.orders), episodes, total, limit, cursor, digest, offset, sources)
}

type experimentAgg struct {
	strategyID     string
	venue          string
	total          int
	sent           int
	filled         int
	uncertain      int
	closed         int
	closedUnpriced int
	pnlOK          bool
	pnl            *big.Rat
}

type experimentView struct {
	strategyID string
	venue      string
	planned    int
	sent       int
	filled     int
	uncertain  int
	pnl        *string
	pnlMissing string // "" when pnl is present
}

func buildExperiments(snap *snapshot) []experimentView {
	groups := map[string]*experimentAgg{}
	get := func(strategy, venue string) *experimentAgg {
		key := strategy + "\x00" + venue
		agg := groups[key]
		if agg == nil {
			agg = &experimentAgg{strategyID: strategy, venue: venue, pnlOK: true, pnl: zeroRat()}
			groups[key] = agg
		}
		return agg
	}
	for _, o := range snap.orders {
		agg := get(o.StrategyID, o.Venue)
		agg.total++
		if o.Status != "planned" && o.Status != "rejected" {
			agg.sent++
		}
		if o.Status == "filled" || o.Status == "partially_filled" || o.Status == "closed" {
			agg.filled++
		}
		if o.Status == "sending" || o.Status == "uncertain" {
			agg.uncertain++
		}
	}
	for _, ep := range buildEpisodes(snap) {
		if !ep.Closed {
			continue
		}
		agg := get(ep.StrategyID, ep.Venue)
		agg.closed++
		if ep.PnLKnown && ep.RealizedPnL != nil {
			if r, ok := parseDecimal(*ep.RealizedPnL); ok {
				agg.pnl = ratAdd(agg.pnl, r)
			} else {
				agg.pnlOK = false
			}
		} else {
			agg.pnlOK = false
		}
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	// Map iteration is random; order by (strategy, venue).
	out := make([]experimentView, 0, len(keys))
	for _, agg := range groups {
		v := experimentView{
			strategyID: agg.strategyID,
			venue:      agg.venue,
			planned:    agg.total,
			sent:       agg.sent,
			filled:     agg.filled,
			uncertain:  agg.uncertain,
		}
		switch {
		case agg.closed == 0:
			v.pnlMissing = reasonNotApplicable
		case !agg.pnlOK:
			v.pnlMissing = reasonIncomplete
		default:
			if out, ok := ratDecimal(agg.pnl); ok {
				v.pnl = &out
			} else {
				o := ratDecimalRounded(agg.pnl, 18)
				v.pnl = &o
			}
		}
		out = append(out, v)
	}
	sortExperiments(out)
	return out
}

func sortExperiments(rows []experimentView) {
	// insertion sort keeps this file free of an extra import and n is small
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0; j-- {
			a, b := rows[j-1], rows[j]
			if a.strategyID < b.strategyID || (a.strategyID == b.strategyID && a.venue <= b.venue) {
				break
			}
			rows[j-1], rows[j] = rows[j], rows[j-1]
		}
	}
}

func (e experimentView) rowMap() map[string]any {
	var pnl any
	if e.pnl != nil {
		pnl = *e.pnl
	}
	return map[string]any{
		"strategy_id":        e.strategyID,
		"experiment_ref":     makeRef("experiment", e.strategyID+"|"+e.venue),
		"environment":        e.venue,
		"planned_count":      e.planned,
		"sent_count":         e.sent,
		"filled_count":       e.filled,
		"uncertain_count":    e.uncertain,
		"episode_pnl_amount": pnl,
		"currency":           currencyFor(e.venue),
		"unit":               "currency",
		"basis":              "inference",
	}
}

func renderExperiments(snap *snapshot, limit int, cursor *string, offset int, digest string, asOf time.Time) autotrader.Result {
	sources := newUnknowns()
	if !snap.ordersOK {
		sources.note("source.mock_strategy_orders", snap.ordersReason)
		return buildExperimentPage(asOf, nil, nil, nil, nil, limit, cursor, digest, offset, sources)
	}
	if snap.candQueried && !snap.candidatesOK {
		sources.note("source.zone_ladder_mock_candidates", snap.candReason)
	}
	exps := buildExperiments(snap)
	maps := make([]map[string]any, len(exps))
	hints := make([]map[string]string, len(exps))
	for i, e := range exps {
		maps[i] = e.rowMap()
		if e.pnlMissing != "" {
			hints[i] = map[string]string{"episode_pnl_amount": e.pnlMissing}
		}
	}
	n := len(exps)
	total := &n
	return buildExperimentPage(asOf, latestDataTime(snap.orders), maps, hints, total, limit, cursor, digest, offset, sources)
}

func buildExperimentPage(
	asOf time.Time,
	dataAsOf *time.Time,
	rows []map[string]any,
	hints []map[string]string,
	total *int,
	limit int,
	cursor *string,
	digest string,
	offset int,
	sources *unknownList,
) autotrader.Result {
	if offset < 0 {
		offset = 0
	}
	if offset > len(rows) {
		offset = len(rows)
	}
	pageEnd := offset + limit
	if pageEnd > len(rows) {
		pageEnd = len(rows)
	}
	page := rows[offset:pageEnd]
	hasMore := pageEnd < len(rows)

	unknowns := newUnknowns()
	for _, item := range sources.items {
		unknowns.note(item["field"], item["reason"])
	}
	if total == nil {
		unknowns.note("total", reasonCountUnavail)
	}
	data := make([]map[string]any, 0, len(page))
	for i, row := range page {
		rowHints := map[string]string{}
		if offset+i < len(hints) && hints[offset+i] != nil {
			rowHints = hints[offset+i]
		}
		for name, value := range row {
			if value != nil {
				continue
			}
			reason := rowHints[name]
			if reason == "" {
				if name == "reason" || name == "missing_reason" {
					reason = reasonNotApplicable
				} else {
					reason = reasonMissingData
				}
			}
			unknowns.note(fmt.Sprintf("data.%d.%s", i, name), reason)
		}
		data = append(data, row)
	}
	var nextCursor any
	if hasMore {
		nextCursor = encodeCursor(pageEnd, digest)
	}
	return autotrader.Result{
		"as_of":       asOf.UTC().Format(time.RFC3339Nano),
		"data_as_of":  isoTime(dataAsOf),
		"timezone":    timezoneName,
		"total":       nullableInt(total),
		"truncated":   hasMore,
		"limit":       limit,
		"cursor":      nullableStringPtr(cursor),
		"next_cursor": nextCursor,
		"unknowns":    unknowns.items,
		"data":        data,
	}
}
