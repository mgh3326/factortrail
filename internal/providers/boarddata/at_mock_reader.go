package boarddata

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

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
	return queryOrders(ctx, tx, query, args...)
}

func queryOrders(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]*mockOrder, error) {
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

func readCandidates(ctx context.Context, tx pgx.Tx, onlyReferenced bool) ([]*zoneCandidate, error) {
	query := `SELECT c.account_ref, c.candidate_key, c.symbol, c.active, c.payload::text
FROM review.zone_ladder_mock_candidates c`
	if onlyReferenced {
		query += ` WHERE EXISTS (
  SELECT 1 FROM review.mock_strategy_orders o
  WHERE o.strategy_id = '` + zoneStrategy + `' AND o.venue = '` + zoneVenue + `'
    AND o.account_ref = c.account_ref AND o.episode_id = c.candidate_key)`
	}
	query += ` ORDER BY c.account_ref, c.candidate_key`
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

func candidateOnlySQL(wherePrefix bool) string {
	query := `FROM review.zone_ladder_mock_candidates c WHERE NOT EXISTS (
  SELECT 1 FROM review.mock_strategy_orders o
  WHERE o.strategy_id = '` + zoneStrategy + `' AND o.venue = '` + zoneVenue + `'
    AND o.account_ref = c.account_ref AND o.episode_id = c.candidate_key)`
	return query
}

func readCandidateOnlyCount(ctx context.Context, tx pgx.Tx) (int, error) {
	var count int64
	if err := tx.QueryRow(ctx, `SELECT count(*)::bigint `+candidateOnlySQL(false)).Scan(&count); err != nil {
		return 0, err
	}
	return int(count), nil
}

func readCandidateOnlyPage(ctx context.Context, tx pgx.Tx, limit, offset int) ([]*zoneCandidate, error) {
	query := `SELECT c.account_ref, c.candidate_key, c.symbol, c.active, c.payload::text ` +
		candidateOnlySQL(false) + ` ORDER BY c.account_ref, c.candidate_key LIMIT $1 OFFSET $2`
	rows, err := tx.Query(ctx, query, limit, offset)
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

func (p *Postgres) loadRoundTrips(ctx context.Context, strategy, venue *string, offset, limit int) (*snapshot, error) {
	candidatesAllowed := (strategy == nil || *strategy == zoneStrategy) &&
		(venue == nil || *venue == zoneVenue)
	snap := &snapshot{ordersOK: true, candidatesOK: true, paged: true}
	err := p.readAT(ctx, func(ctx context.Context, tx pgx.Tx) error {
		orders, err := withSavepoint(ctx, tx, func(sp pgx.Tx) ([]*mockOrder, error) {
			return readOrders(ctx, sp, strategy, venue, true)
		})
		if err != nil {
			snap.ordersOK = false
			snap.ordersReason = sourceErrorReason(err)
			return nil
		}
		if len(orders) > maxSourceRows {
			snap.ordersCap = true
			return nil
		}
		snap.orders = orders
		hasZone := false
		for _, o := range orders {
			if isZoneRow(o) {
				hasZone = true
				break
			}
		}
		if candidatesAllowed && hasZone {
			snap.candQueried = true
			cands, err := withSavepoint(ctx, tx, func(sp pgx.Tx) ([]*zoneCandidate, error) {
				return readCandidates(ctx, sp, true)
			})
			if err != nil {
				snap.candidatesOK = false
				snap.candReason = sourceErrorReason(err)
			} else {
				snap.candidates = cands
			}
		}
		journalSnap := &snapshot{orders: orders, candidates: snap.candidates, candidatesOK: snap.candidatesOK}
		journalEpisodes := buildEpisodes(journalSnap)

		if !candidatesAllowed {
			total := len(journalEpisodes)
			start := minInt(offset, total)
			end := minInt(start+limit, total)
			snap.pageEpisodes = journalEpisodes[start:end]
			snap.pageTotal = &total
			snap.pageHasMore = end < total
			return nil
		}
		if snap.candQueried && !snap.candidatesOK {
			start := minInt(offset, len(journalEpisodes))
			end := minInt(start+limit, len(journalEpisodes))
			snap.pageEpisodes = journalEpisodes[start:end]
			snap.pageTotal = nil
			snap.pageHasMore = end < len(journalEpisodes)
			return nil
		}
		snap.candQueried = true
		candidateOnlyCount, err := withSavepoint(ctx, tx, func(sp pgx.Tx) (int, error) {
			return readCandidateOnlyCount(ctx, sp)
		})
		if err != nil {
			snap.candidatesOK = false
			snap.candReason = sourceErrorReason(err)
			start := minInt(offset, len(journalEpisodes))
			end := minInt(start+limit, len(journalEpisodes))
			snap.pageEpisodes = journalEpisodes[start:end]
			snap.pageTotal = nil
			snap.pageHasMore = end < len(journalEpisodes)
			return nil
		}
		total := len(journalEpisodes) + candidateOnlyCount
		start := minInt(offset, len(journalEpisodes))
		end := minInt(offset+limit, len(journalEpisodes))
		if start > end {
			start = end
		}
		page := append([]episodeView(nil), journalEpisodes[start:end]...)
		remaining := limit - len(page)
		candidateOffset := offset - len(journalEpisodes)
		if candidateOffset < 0 {
			candidateOffset = 0
		}
		if remaining > 0 && candidateOffset < candidateOnlyCount {
			cands, err := withSavepoint(ctx, tx, func(sp pgx.Tx) ([]*zoneCandidate, error) {
				return readCandidateOnlyPage(ctx, sp, remaining, candidateOffset)
			})
			if err != nil {
				snap.candidatesOK = false
				snap.candReason = sourceErrorReason(err)
				snap.pageEpisodes = page
				snap.pageTotal = nil
				snap.pageHasMore = end < len(journalEpisodes)
				return nil
			}
			for _, cand := range cands {
				page = append(page, buildCandidateOnlyEpisode(cand))
			}
		}
		snap.pageEpisodes = page
		snap.pageTotal = &total
		snap.pageHasMore = offset+len(page) < total
		return nil
	})
	if err != nil {
		return nil, scoringReadError(ctx, err)
	}
	return snap, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

type experimentGroupHeader struct {
	strategyID string
	venue      string
	planned    int64
	sent       int64
	filled     int64
	uncertain  int64
	lastAt     *time.Time
}

const maxExperimentEvidenceRows = 5000

type experimentPageSnapshot struct {
	headers        []experimentGroupHeader
	pageHeaders    []experimentGroupHeader
	evidenceCapped bool
	orders         []*mockOrder
	candidates     []*zoneCandidate
	ordersOK       bool
	ordersReason   string
	candidatesOK   bool
	candQueried    bool
	candReason     string
	dataAsOf       *time.Time
}

func readExperimentHeaders(ctx context.Context, tx pgx.Tx, strategy *string) ([]experimentGroupHeader, error) {
	query := `SELECT o.strategy_id, o.venue,
  count(*)::bigint,
  count(*) FILTER (WHERE o.status NOT IN ('planned', 'rejected'))::bigint,
  count(*) FILTER (WHERE o.status IN ('filled', 'partially_filled', 'closed'))::bigint,
  count(*) FILTER (WHERE o.status IN ('sending', 'uncertain'))::bigint,
  max(coalesce(o.closed_at, o.opened_at)) AS last_at
FROM review.mock_strategy_orders o`
	var args []any
	if strategy != nil {
		args = append(args, *strategy)
		query += ` WHERE o.strategy_id = $1`
	}
	query += ` GROUP BY o.strategy_id, o.venue ORDER BY o.strategy_id, o.venue`
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []experimentGroupHeader
	for rows.Next() {
		var h experimentGroupHeader
		var lastAt pgtype.Timestamptz
		if err := rows.Scan(&h.strategyID, &h.venue, &h.planned, &h.sent, &h.filled, &h.uncertain, &lastAt); err != nil {
			return nil, err
		}
		if lastAt.Valid && lastAt.InfinityModifier == pgtype.Finite {
			t := lastAt.Time.UTC()
			h.lastAt = &t
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func readOrdersForGroups(ctx context.Context, tx pgx.Tx, groups []experimentGroupHeader) ([]*mockOrder, error) {
	if len(groups) == 0 {
		return nil, nil
	}
	where := make([]string, 0, len(groups))
	args := make([]any, 0, len(groups)*2)
	for _, g := range groups {
		args = append(args, g.strategyID, g.venue)
		where = append(where, fmt.Sprintf("(o.strategy_id = $%d AND o.venue = $%d)", len(args)-1, len(args)))
	}
	query := `SELECT ` + orderColumns + ` FROM review.mock_strategy_orders o WHERE ` +
		strings.Join(where, " OR ") + ` ORDER BY o.id LIMIT ` + fmt.Sprintf("%d", maxExperimentEvidenceRows+1)
	return queryOrders(ctx, tx, query, args...)
}

func (p *Postgres) loadExperimentsPage(ctx context.Context, strategy *string, offset, limit int) (*experimentPageSnapshot, error) {
	snap := &experimentPageSnapshot{ordersOK: true, candidatesOK: true}
	err := p.readAT(ctx, func(ctx context.Context, tx pgx.Tx) error {
		headers, err := withSavepoint(ctx, tx, func(sp pgx.Tx) ([]experimentGroupHeader, error) {
			return readExperimentHeaders(ctx, sp, strategy)
		})
		if err != nil {
			snap.ordersOK = false
			snap.ordersReason = sourceErrorReason(err)
			return nil
		}
		snap.headers = headers
		for _, h := range headers {
			snap.dataAsOf = latestTime(snap.dataAsOf, h.lastAt)
		}
		if len(headers) == 0 {
			return nil
		}
		start := offset
		if start < 0 {
			start = 0
		}
		if start > len(headers) {
			start = len(headers)
		}
		end := start + limit
		if end > len(headers) {
			end = len(headers)
		}
		pageGroups := headers[start:end]
		snap.pageHeaders = pageGroups
		if len(pageGroups) > 0 {
			orders, err := withSavepoint(ctx, tx, func(sp pgx.Tx) ([]*mockOrder, error) {
				return readOrdersForGroups(ctx, sp, pageGroups)
			})
			if err != nil {
				snap.ordersOK = false
				snap.ordersReason = sourceErrorReason(err)
				return nil
			}
			if len(orders) > maxExperimentEvidenceRows {
				snap.evidenceCapped = true
			} else {
				snap.orders = orders
			}
		}
		hasZone := false
		for _, g := range pageGroups {
			if g.strategyID == zoneStrategy && g.venue == zoneVenue {
				hasZone = true
				break
			}
		}
		if hasZone {
			snap.candQueried = true
			cands, err := withSavepoint(ctx, tx, func(sp pgx.Tx) ([]*zoneCandidate, error) {
				return readCandidates(ctx, sp, true)
			})
			if err != nil {
				snap.candidatesOK = false
				snap.candReason = sourceErrorReason(err)
			} else {
				snap.candidates = cands
			}
		}
		return nil
	})
	if err != nil {
		return nil, scoringReadError(ctx, err)
	}
	return snap, nil
}

// MockRoundTrips serves GET /trading/api/retro/v1/mock_round_trips from the
// shared board read-only PostgreSQL pool.
func (p *Postgres) MockRoundTrips(ctx context.Context, params *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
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
	digest := readerParamsDigest("mock_round_trips", map[string]*string{
		"strategy_id": strategy,
		"venue":       venue,
	})
	offset, callErr := decodeCursor(params.Cursor, digest)
	if callErr != nil {
		return nil, callErr
	}
	snap, err := p.loadRoundTrips(ctx, strategy, venue, offset, limit)
	if err != nil {
		return nil, err
	}
	return renderRoundTrips(snap, limit, params.Cursor, offset, digest, time.Now().UTC()), nil
}

// MockExperiments serves GET /trading/api/retro/v1/mock_experiments from the
// shared board read-only PostgreSQL pool.
func (p *Postgres) MockExperiments(ctx context.Context, params *autotrader.MockExperimentsParams) (autotrader.Result, error) {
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
	digest := readerParamsDigest("mock_experiments", map[string]*string{"strategy_id": strategy})
	offset, callErr := decodeCursor(params.Cursor, digest)
	if callErr != nil {
		return nil, callErr
	}
	snap, err := p.loadExperimentsPage(ctx, strategy, offset, limit)
	if err != nil {
		return nil, err
	}
	return renderExperimentPage(snap, limit, params.Cursor, offset, digest, time.Now().UTC()), nil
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
	if snap.candQueried && !snap.candidatesOK {
		sources.note("source.zone_ladder_mock_candidates", snap.candReason)
	}
	if snap.paged {
		return buildEpisodeEnvelope(asOf, latestDataTime(snap.orders), snap.pageEpisodes,
			snap.pageTotal, limit, cursor, digest, offset, snap.pageHasMore, sources)
	}
	episodes := buildEpisodes(snap)
	var total *int
	if !snap.candQueried || snap.candidatesOK {
		n := len(episodes)
		total = &n
	}
	return buildPage(asOf, latestDataTime(snap.orders), episodes, total, limit, cursor, digest, offset, sources)
}

func buildEpisodeEnvelope(
	asOf time.Time,
	dataAsOf *time.Time,
	page []episodeView,
	total *int,
	limit int,
	cursor *string,
	digest string,
	offset int,
	hasMore bool,
	sources *unknownList,
) autotrader.Result {
	unknowns := newUnknowns()
	for _, item := range sources.items {
		unknowns.note(item["field"], item["reason"])
	}
	if total == nil {
		unknowns.note("total", reasonCountUnavail)
	}
	data := make([]map[string]any, 0, len(page))
	for i, ep := range page {
		row := ep.rowMap()
		if ep.State == "closed" && ep.Reason == "" {
			for name, value := range row {
				if value != nil {
					continue
				}
				reason := reasonMissingData
				if name == "reason" || name == "missing_reason" {
					reason = reasonNotApplicable
				}
				unknowns.note(fmt.Sprintf("data.%d.%s", i, name), reason)
			}
		}
		data = append(data, row)
	}
	var nextCursor any
	if hasMore && len(page) > 0 {
		nextCursor = encodeCursor(offset+len(page), digest)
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

func markZonePnlUnknown(rows []experimentView) {
	for i := range rows {
		if rows[i].strategyID == zoneStrategy && rows[i].venue == zoneVenue {
			rows[i].pnl = nil
			rows[i].pnlMissing = reasonIncomplete
		}
	}
}

func experimentMaps(exps []experimentView) ([]map[string]any, []map[string]string) {
	maps := make([]map[string]any, len(exps))
	hints := make([]map[string]string, len(exps))
	for i, e := range exps {
		maps[i] = e.rowMap()
		if e.pnlMissing != "" {
			hints[i] = map[string]string{"episode_pnl_amount": e.pnlMissing}
		}
	}
	return maps, hints
}

func renderExperiments(snap *snapshot, limit int, cursor *string, offset int, digest string, asOf time.Time) autotrader.Result {
	sources := newUnknowns()
	if !snap.ordersOK {
		sources.note("source.mock_strategy_orders", snap.ordersReason)
		return buildExperimentEnvelope(asOf, nil, nil, nil, nil, limit, cursor, digest, offset, false, sources)
	}
	if snap.candQueried && !snap.candidatesOK {
		sources.note("source.zone_ladder_mock_candidates", snap.candReason)
	}
	exps := buildExperiments(snap)
	if snap.candQueried && !snap.candidatesOK {
		markZonePnlUnknown(exps)
	}
	maps, hints := experimentMaps(exps)
	n := len(exps)
	total := &n
	return buildExperimentPage(asOf, latestDataTime(snap.orders), maps, hints, total, limit, cursor, digest, offset, sources)
}

func renderExperimentPage(snap *experimentPageSnapshot, limit int, cursor *string, offset int, digest string, asOf time.Time) autotrader.Result {
	sources := newUnknowns()
	if !snap.ordersOK {
		sources.note("source.mock_strategy_orders", snap.ordersReason)
		return buildExperimentEnvelope(asOf, nil, nil, nil, nil, limit, cursor, digest, offset, false, sources)
	}
	if snap.candQueried && !snap.candidatesOK {
		sources.note("source.zone_ladder_mock_candidates", snap.candReason)
	}
	var exps []experimentView
	if snap.evidenceCapped {
		exps = make([]experimentView, 0, len(snap.pageHeaders))
		for _, h := range snap.pageHeaders {
			exps = append(exps, experimentView{
				strategyID: h.strategyID,
				venue:      h.venue,
				planned:    int(h.planned),
				sent:       int(h.sent),
				filled:     int(h.filled),
				uncertain:  int(h.uncertain),
				pnlMissing: reasonIncomplete,
			})
		}
		sortExperiments(exps)
	} else {
		pageSnap := &snapshot{
			orders: snap.orders, candidates: snap.candidates,
			ordersOK: true, candidatesOK: snap.candidatesOK,
			candQueried: snap.candQueried,
		}
		exps = buildExperiments(pageSnap)
	}
	if snap.candQueried && !snap.candidatesOK {
		markZonePnlUnknown(exps)
	}
	maps, hints := experimentMaps(exps)
	totalGroups := len(snap.headers)
	total := &totalGroups
	hasMore := offset+len(exps) < totalGroups
	return buildExperimentEnvelope(asOf, snap.dataAsOf, maps, hints, total, limit, cursor, digest, offset, hasMore, sources)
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
	pageHints := []map[string]string(nil)
	if offset < len(hints) {
		pageHints = hints[offset:pageEnd]
	}
	return buildExperimentEnvelope(asOf, dataAsOf, rows[offset:pageEnd], pageHints, total, limit, cursor, digest, offset, pageEnd < len(rows), sources)
}

func buildExperimentEnvelope(
	asOf time.Time,
	dataAsOf *time.Time,
	page []map[string]any,
	hints []map[string]string,
	total *int,
	limit int,
	cursor *string,
	digest string,
	offset int,
	hasMore bool,
	sources *unknownList,
) autotrader.Result {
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
		if i < len(hints) && hints[i] != nil {
			rowHints = hints[i]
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
	if hasMore && len(page) > 0 {
		nextCursor = encodeCursor(offset+len(page), digest)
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
