// Package barlab reads published barlab result tables through a read-only
// PostgreSQL connection. It owns no writes and performs no computation.
package barlab

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const timeout = 15 * time.Second

type Reader struct {
	pool     *pgxpool.Pool
	ownsPool bool
}

func Open(ctx context.Context, dsn string) (*Reader, error) {
	cfg, err := postgresConfig(dsn)
	if err != nil {
		return nil, err
	}
	return openWithConfig(ctx, cfg)
}

func openWithConfig(ctx context.Context, cfg *pgxpool.Config) (*Reader, error) {
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("barlab PostgreSQL pool could not be created")
	}
	return &Reader{pool: p, ownsPool: true}, nil
}

// NewReader shares the board's existing read-only pool.
func NewReader(pool *pgxpool.Pool) *Reader { return &Reader{pool: pool} }

func databaseConfig(adminDSN, dbName string) (*pgxpool.Config, error) {
	cfg, err := postgresConfig(adminDSN)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Database = dbName
	return cfg, nil
}

func postgresConfig(dsn string) (*pgxpool.Config, error) {
	invalid := errors.New("board PostgreSQL DSN must be a PostgreSQL URL with an explicit user, host and database")
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() == "" || u.User == nil || u.User.Username() == "" || strings.Trim(u.Path, "/") == "" || u.Fragment != "" {
		return nil, invalid
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, invalid
	}
	for k := range q {
		if k != "sslmode" && k != "sslrootcert" && k != "sslcert" && k != "sslkey" {
			return nil, invalid
		}
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, invalid
	}
	cfg.ConnConfig.RuntimeParams = map[string]string{"default_transaction_read_only": "on", "statement_timeout": "14000", "search_path": "pg_catalog"}
	cfg.ConnConfig.ConnectTimeout = timeout
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	cfg.MaxConns = 4
	cfg.MinConns = 0
	cfg.MinIdleConns = 0
	return cfg, nil
}

func (r *Reader) Close() {
	if r.ownsPool {
		r.pool.Close()
	}
}

// Check verifies the connection and SELECT access to every relation used by
// the switched readers before the board starts serving requests.
func (r *Reader) Check(ctx context.Context) error {
	tx, c, cancel, err := r.begin(ctx)
	if err != nil {
		return errors.New("barlab PostgreSQL is unavailable")
	}
	defer cancel()
	defer tx.Rollback(c)
	checks := []string{
		`SELECT id FROM public.kr_signal_runs LIMIT 0`,
		`SELECT id,run_id,symbol,signal,stage,definition_version FROM public.kr_signal_events LIMIT 0`,
		`SELECT symbol,name,exchange FROM public.kr_symbol_universe LIMIT 0`,
		`SELECT market,payload FROM review.candidate_scoring_runs LIMIT 0`,
		`SELECT id FROM public.kr_swing_signals LIMIT 0`,
		`SELECT signal_id,kind,horizon,fill_status FROM public.kr_swing_outcomes LIMIT 0`,
		`SELECT id,preset_id,session_date FROM public.kr_screener_runs LIMIT 0`,
		`SELECT run_id,symbol,rank,metric_values FROM public.kr_screener_rows LIMIT 0`,
		`SELECT id,session_date FROM public.kr_grade_runs LIMIT 0`,
		`SELECT run_id,symbol,sector,points,letters,missing_inputs,reasons FROM public.kr_grade_rows LIMIT 0`,
		`SELECT session_date,definition_version FROM public.kr_market_temperature LIMIT 0`,
		`SELECT market,symbol,listing,session_date,definition_version FROM public.technical_rating LIMIT 0`,
	}
	for _, q := range checks {
		rows, err := tx.Query(c, q)
		if err != nil {
			return errors.New("barlab PostgreSQL result-table access is unavailable")
		}
		rows.Close()
		if rows.Err() != nil {
			return errors.New("barlab PostgreSQL result-table access is unavailable")
		}
	}
	return nil
}

func (r *Reader) begin(ctx context.Context) (pgx.Tx, context.Context, context.CancelFunc, error) {
	c, cancel := context.WithTimeout(ctx, timeout)
	tx, err := r.pool.BeginTx(c, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		cancel()
		return nil, nil, nil, err
	}
	if _, err := tx.Exec(c, "SET LOCAL statement_timeout = '14000ms'"); err != nil {
		_ = tx.Rollback(c)
		cancel()
		return nil, nil, nil, err
	}
	return tx, c, cancel, nil
}

func decodeJSON[T any](raw []byte, dst *T) error {
	if len(raw) == 0 {
		return errors.New("empty barlab result")
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.UseNumber()
	return d.Decode(dst)
}

func (r *Reader) KRSwingSignals(ctx context.Context, day string) (autotrader.KRSwingSignals, error) {
	var out autotrader.KRSwingSignals
	tx, c, cancel, err := r.begin(ctx)
	if err != nil {
		return out, err
	}
	defer cancel()
	defer tx.Rollback(c)
	const q = `WITH rows AS (SELECT s.id,s.rule_version,s.session_date,s.symbol,s.grp,s.display_only,s.close,s.conditions,s.capture_time,s.capture_source,s.first_enterable_at,s.universe_basis,
 CASE WHEN bool_or(o.kind='first_touch') THEN 'completed' ELSE 'observing' END AS status,
 COALESCE(jsonb_agg(jsonb_build_object('kind',o.kind,'horizon',o.horizon,'fill_status',o.fill_status,'entry_session',o.entry_session,'entry_price',o.entry_price::text,'exit_session',o.exit_session,'net_return',o.net_return::text,'mfe',o.mfe::text,'mae',o.mae::text,'touch_result',o.touch_result,'touch_session',o.touch_session) ORDER BY o.kind,o.horizon) FILTER (WHERE o.kind IS NOT NULL),'[]'::jsonb) AS outcomes
 FROM public.kr_swing_signals s LEFT JOIN public.kr_swing_outcomes o ON o.signal_id=s.id WHERE s.session_date=$1::date GROUP BY s.id)
 SELECT jsonb_build_object('schema_version','kr-swing-signals/v1','session_date',$1::text,'signals',COALESCE(jsonb_agg(jsonb_build_object(
 'signal_id',s.id,'rule_version',s.rule_version,'session_date',s.session_date::text,'symbol',s.symbol,'group',s.grp,'display_only',s.display_only,'close',s.close::text,
	 'conditions',s.conditions,'capture_time',s.capture_time,'capture_source',s.capture_source,'first_enterable_at',s.first_enterable_at,'universe_basis',s.universe_basis,'status',s.status,'outcomes',s.outcomes
 ) ORDER BY s.symbol,s.grp,s.id),'[]'::jsonb)) FROM rows s`
	var raw []byte
	err = tx.QueryRow(c, q, day).Scan(&raw)
	if err == nil {
		err = decodeJSON(raw, &out)
	}
	if err != nil {
		return autotrader.KRSwingSignals{}, err
	}
	return out, nil
}

// KRSignals returns one stored event page and its run summary from a single
// REPEATABLE READ snapshot. Bar values and signal_values remain JSON numbers
// or strings exactly as stored by barlab.
func (r *Reader) KRSignals(ctx context.Context, day, signal string, offset int) (autotrader.KRSignalPage, error) {
	var out autotrader.KRSignalPage
	tx, c, cancel, err := r.begin(ctx)
	if err != nil {
		return out, err
	}
	defer cancel()
	defer tx.Rollback(c)
	const runQ = `SELECT id,session_date,computed_at,input_basis_at,last_good_receipt_at,definition_versions,backfilled,universe_basis,counts,count(*) OVER() AS run_count FROM public.kr_signal_runs WHERE session_date=$1::date ORDER BY computed_at DESC,id DESC LIMIT 1`
	var runID int64
	var date time.Time
	var computed, basis, receipt *time.Time
	var versionsRaw, countsRaw []byte
	var backfilled bool
	var universe string
	var runCount int
	err = tx.QueryRow(c, runQ, day).Scan(&runID, &date, &computed, &basis, &receipt, &versionsRaw, &backfilled, &universe, &countsRaw, &runCount)
	if errors.Is(err, pgx.ErrNoRows) {
		out = autotrader.KRSignalPage{SchemaVersion: "kr-signals/v1", SessionDate: day, Rows: []autotrader.KRSignalRow{}}
		return out, nil
	}
	if err != nil {
		return out, err
	}
	var versions map[string]string
	if err = json.Unmarshal(versionsRaw, &versions); err != nil {
		return out, err
	}
	var runCounts struct {
		High52 autotrader.KRSignalCount `json:"high52"`
		Vol    autotrader.KRSignalCount `json:"vol"`
		RS     autotrader.KRSignalCount `json:"rs"`
	}
	if len(countsRaw) > 0 {
		if err = json.Unmarshal(countsRaw, &runCounts); err != nil {
			return out, err
		}
	}
	out.SchemaVersion = "kr-signals/v1"
	out.SessionDate = day
	out.Run = &autotrader.KRSignalRun{InputBasisAt: basis, LastGoodReceipt: receipt, Counts: runCounts}
	var scoringCutoff *time.Time
	if scoreErr := tx.QueryRow(c, `SELECT cutoff_at FROM review.candidate_scoring_runs WHERE market='kr' ORDER BY cutoff_at DESC,stored_at DESC,id DESC LIMIT 1`).Scan(&scoringCutoff); scoreErr != nil && !errors.Is(scoreErr, pgx.ErrNoRows) {
		return autotrader.KRSignalPage{}, scoreErr
	}
	if scoringCutoff != nil {
		out.ScoringRun = &autotrader.KRSignalScoringRun{CutoffAt: *scoringCutoff}
	}
	const q = `WITH selected AS (SELECT definition_versions FROM public.kr_signal_runs WHERE session_date=$1::date ORDER BY computed_at DESC,id DESC LIMIT 1)
	SELECT count(*) FROM public.kr_signal_events e CROSS JOIN selected s WHERE e.session_date=$1::date AND ($2::text='' OR e.signal=$2)
	AND EXISTS (SELECT 1 FROM jsonb_each_text(s.definition_versions) v WHERE v.key=e.signal AND v.value=e.definition_version)`
	if err = tx.QueryRow(c, q, day, signal).Scan(&out.Total); err != nil {
		return autotrader.KRSignalPage{}, err
	}
	const rowsQ = `WITH selected AS (SELECT definition_versions FROM public.kr_signal_runs WHERE session_date=$1::date ORDER BY computed_at DESC,id DESC LIMIT 1), latest AS (
	 SELECT id,payload FROM review.candidate_scoring_runs WHERE market='kr' ORDER BY cutoff_at DESC,stored_at DESC,id DESC LIMIT 1
), page AS (
		 SELECT e.symbol,COALESCE(u.name,'') AS name,e.signal,e.stage,e.signal_values,e.first_captured_at,e.run_id,r.backfilled,
	 EXISTS (SELECT 1 FROM latest l2 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(l2.payload->'buy')='array' THEN l2.payload->'buy' ELSE '[]'::jsonb END) b WHERE b->>'symbol'=e.symbol)
	 OR EXISTS (SELECT 1 FROM latest l3 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(l3.payload->'sell')='array' THEN l3.payload->'sell' ELSE '[]'::jsonb END) x WHERE x->>'symbol'=e.symbol) AS candidate
	 FROM public.kr_signal_events e JOIN public.kr_signal_runs r ON r.id=e.run_id LEFT JOIN public.kr_symbol_universe u ON u.symbol=e.symbol CROSS JOIN selected s
	 WHERE e.session_date=$1::date AND ($2::text='' OR e.signal=$2) AND EXISTS (SELECT 1 FROM jsonb_each_text(s.definition_versions) v WHERE v.key=e.signal AND v.value=e.definition_version)
 ORDER BY CASE e.signal WHEN 'high52' THEN 1 WHEN 'vol' THEN 2 ELSE 3 END,e.stage,e.symbol LIMIT $3 OFFSET $4
)
	SELECT COALESCE(jsonb_agg(jsonb_build_object('symbol',p.symbol,'name',p.name,'signal',p.signal,'stage',p.stage,'values',p.signal_values,'first_captured_at',p.first_captured_at,'candidate',jsonb_build_object('in_latest_run',p.candidate)) ORDER BY CASE p.signal WHEN 'high52' THEN 1 WHEN 'vol' THEN 2 ELSE 3 END,p.stage,p.symbol),'[]'::jsonb) FROM page p`
	var raw []byte
	if err = tx.QueryRow(c, rowsQ, day, signal, autotrader.KRSignalsPageSize, offset).Scan(&raw); err != nil {
		return autotrader.KRSignalPage{}, err
	}
	if err = decodeJSON(raw, &out.Rows); err != nil {
		return autotrader.KRSignalPage{}, err
	}
	if out.Rows == nil {
		out.Rows = []autotrader.KRSignalRow{}
	}
	if err != nil {
		return autotrader.KRSignalPage{}, err
	}
	return out, nil
}

func (r *Reader) ScreenerRuns(ctx context.Context, preset, day string) (autotrader.KRScreenerRuns, error) {
	var out autotrader.KRScreenerRuns
	tx, c, cancel, err := r.begin(ctx)
	if err != nil {
		return out, err
	}
	defer cancel()
	defer tx.Rollback(c)
	const q = `SELECT jsonb_build_object('schema_version','kr-screener/v1','preset',$1::text,'session_date',$2::text,'input_freshness','{}'::jsonb,'runs',COALESCE(jsonb_agg(jsonb_build_object('id',r.id,'preset_id',r.preset_id,'version',r.preset_version,'session_date',r.session_date,'computed_at',r.computed_at,'cutoff',r.cutoff,'input_basis',r.input_basis,'status',r.status,'checked',r.checked,'passed',r.passed,'undeterminable_symbols',r.undeterminable_symbols,'undeterminable',r.undeterminable,'missing_metrics',r.missing_metrics,'caveats',r.caveats,'rows',COALESCE((SELECT jsonb_agg(jsonb_build_object('symbol',p.symbol,'rank',p.rank,'metric_values',p.metric_values) ORDER BY p.rank) FROM public.kr_screener_rows p WHERE p.run_id=r.id),'[]'::jsonb)) ORDER BY r.computed_at DESC,r.id DESC),'[]'::jsonb)) FROM public.kr_screener_runs r WHERE r.preset_id=$1 AND r.session_date=$2::date`
	var raw []byte
	err = tx.QueryRow(c, q, preset, day).Scan(&raw)
	if err == nil {
		err = decodeJSON(raw, &out)
	}
	if err != nil {
		return autotrader.KRScreenerRuns{}, err
	}
	return out, nil
}

func (r *Reader) Grades(ctx context.Context, day string) (autotrader.KRGrades, error) {
	var out autotrader.KRGrades
	tx, c, cancel, err := r.begin(ctx)
	if err != nil {
		return out, err
	}
	defer cancel()
	defer tx.Rollback(c)
	const q = `WITH latest AS (SELECT * FROM public.kr_grade_runs WHERE session_date=$1::date ORDER BY computed_at DESC,id DESC LIMIT 1) SELECT jsonb_build_object('schema_version','kr-grades/v1','session_date',$1::text,'input_freshness','{}'::jsonb,'run',COALESCE((SELECT jsonb_build_object('id',g.id,'definition_version',g.definition_version,'session_date',g.session_date,'computed_at',g.computed_at,'cutoff',g.cutoff,'input_basis',g.input_basis,'row_count',g.row_count,'rows',COALESCE((SELECT jsonb_agg(jsonb_build_object('symbol',x.symbol,'sector',x.sector,'points',x.points,'letters',x.letters,'missing_inputs',x.missing_inputs,'reasons',x.reasons) ORDER BY x.symbol) FROM public.kr_grade_rows x WHERE x.run_id=g.id),'[]'::jsonb)) FROM latest g),'null'::jsonb))`
	var raw []byte
	err = tx.QueryRow(c, q, day).Scan(&raw)
	if err == nil {
		err = decodeJSON(raw, &out)
	}
	if err != nil {
		return autotrader.KRGrades{}, err
	}
	return out, nil
}

func (r *Reader) MarketTemperatures(ctx context.Context, from, to string) (autotrader.KRMarketTemperatures, error) {
	var out autotrader.KRMarketTemperatures
	tx, c, cancel, err := r.begin(ctx)
	if err != nil {
		return out, err
	}
	defer cancel()
	defer tx.Rollback(c)
	const q = `SELECT jsonb_build_object('schema_version','kr-market-temperature/v1','sessions',COALESCE(jsonb_agg(jsonb_build_object('session_date',session_date,'long_trend',long_trend,'short_trend',short_trend,'rising_share',rising_share,'near_high',near_high,'overheat_minus_oversold',overheat_minus_oversold,'counts',counts,'composite',composite,'composite_basis',composite_basis,'definition_version',definition_version,'computed_at',computed_at,'input_basis_at',input_basis_at,'backfilled',backfilled) ORDER BY session_date,definition_version),'[]'::jsonb)) FROM public.kr_market_temperature WHERE session_date BETWEEN $1::date AND $2::date`
	var raw []byte
	err = tx.QueryRow(c, q, from, to).Scan(&raw)
	if err == nil {
		err = decodeJSON(raw, &out)
	}
	if err != nil {
		return autotrader.KRMarketTemperatures{}, err
	}
	return out, nil
}

const technicalRatingDefinition = "technical-rating/v1"

func (r *Reader) TechnicalRatings(ctx context.Context, day string) (autotrader.KRTechnicalRatings, error) {
	var out autotrader.KRTechnicalRatings
	tx, c, cancel, err := r.begin(ctx)
	if err != nil {
		return out, err
	}
	defer cancel()
	defer tx.Rollback(c)
	const q = `SELECT jsonb_build_object('schema_version','technical-rating/v1','ratings',COALESCE(jsonb_agg(jsonb_build_object('symbol',symbol,'listing',listing,'rating_all',rating_all,'rating_ma',rating_ma,'rating_other',rating_other) ORDER BY symbol),'[]'::jsonb)) FROM public.technical_rating WHERE market='kr' AND session_date=$1::date AND definition_version=$2`
	var raw []byte
	err = tx.QueryRow(c, q, day, technicalRatingDefinition).Scan(&raw)
	if err == nil {
		err = decodeJSON(raw, &out)
	}
	if err != nil {
		return autotrader.KRTechnicalRatings{}, err
	}
	return out, nil
}
