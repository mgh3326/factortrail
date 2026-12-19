package boarddata

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// public.chart_pattern_runs has no index besides its primary key, so the
// per-key lookup must order by id alone to stop early.
func TestPatternLatestRunQueryOrdersByPrimaryKey(t *testing.T) {
	query := strings.Join(strings.Fields(patternLatestRunQuery), " ")
	if !strings.HasSuffix(query, "WHERE market = $1 AND timeframe = $2 ORDER BY id DESC LIMIT 1") {
		t.Fatalf("latest-run query = %q", query)
	}
}

type patternPlanNode struct {
	NodeType      string            `json:"Node Type"`
	IndexName     string            `json:"Index Name"`
	ScanDirection string            `json:"Scan Direction"`
	RowsRemoved   float64           `json:"Rows Removed by Filter"`
	SharedHit     int64             `json:"Shared Hit Blocks"`
	SharedRead    int64             `json:"Shared Read Blocks"`
	Plans         []patternPlanNode `json:"Plans"`
}

func TestPatternLatestRunLargeTablePostgres(t *testing.T) {
	admin, dsn := publicMinuteFixtureDB(t)
	ctx := context.Background()
	// The column and index shape of the AT migration that owns these tables,
	// filled with 200,000 synthetic runs. us/1d has only the oldest run and
	// us/1h has none.
	if _, err := admin.Exec(ctx, `
		CREATE TABLE public.chart_pattern_runs (
		    id bigserial PRIMARY KEY, market text NOT NULL, timeframe text NOT NULL,
		    definition_version text NOT NULL, computed_at timestamptz NOT NULL DEFAULT now(),
		    input_basis_at timestamptz, backfilled boolean NOT NULL, counts jsonb NOT NULL);
		CREATE TABLE public.chart_pattern_events (
		    id bigserial PRIMARY KEY, market text, timeframe text, definition_version text,
		    symbol text, venue text, kind text, direction text, state text,
		    start_at timestamptz, breakout_at timestamptz, breakout_level numeric, target numeric,
		    stop_tight numeric, stop_wide numeric, height numeric, anchors jsonb,
		    first_captured_at timestamptz);
		CREATE TABLE public.chart_pattern_stats (
		    id bigserial PRIMARY KEY, run_id bigint, kind text, direction text, sample_count bigint,
		    target_before_tight_stop_rate numeric, target_before_wide_stop_rate numeric,
		    expectancy_r_tight numeric, expectancy_r_wide numeric,
		    median_planned_rr_tight numeric, median_planned_rr_wide numeric, cost_bps numeric,
		    reasons jsonb);
		CREATE TABLE public.kr_symbol_universe (symbol text, name text);
		CREATE TABLE public.us_symbol_universe (symbol text, name_kr text, name_en text);
		INSERT INTO public.chart_pattern_runs
		    (market, timeframe, definition_version, computed_at, backfilled, counts)
		VALUES ('us', '1d', 'synthetic-old', '2020-01-01 00:00Z', false, '{}');
		INSERT INTO public.chart_pattern_runs
		    (market, timeframe, definition_version, computed_at, backfilled, counts)
		SELECT (ARRAY['kr','kr','upbit','upbit','binance','binance','binance'])[1 + n % 7],
		       (ARRAY['1d','1h','1d','1h','1d','1h','4h'])[1 + n % 7],
		       'synthetic', timestamptz '2021-01-01 00:00Z' + n * interval '1 minute', false, '{}'
		FROM generate_series(1, 200000) AS n;
		ANALYZE public.chart_pattern_runs;`); err != nil {
		t.Fatal(err)
	}

	var raw []byte
	if err := admin.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+patternLatestRunQuery,
		pgx.QueryExecModeSimpleProtocol, "kr", "1d").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var explained []struct {
		Plan          patternPlanNode
		ExecutionTime float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &explained); err != nil || len(explained) != 1 {
		t.Fatalf("plan = %s: %v", raw, err)
	}
	limit := explained[0].Plan
	if limit.NodeType != "Limit" || len(limit.Plans) != 1 {
		t.Fatalf("plan = %s", raw)
	}
	scan := limit.Plans[0]
	if scan.NodeType != "Index Scan" || scan.ScanDirection != "Backward" ||
		scan.IndexName != "chart_pattern_runs_pkey" {
		t.Fatalf("latest run does not walk the primary key backward: %s", raw)
	}
	if scan.RowsRemoved >= 7 || limit.SharedHit+limit.SharedRead > 10 {
		t.Fatalf("latest run read more than the newest rows: %s", raw)
	}
	t.Logf("latest run of 200001: %.3f ms, %d blocks", explained[0].ExecutionTime, limit.SharedHit+limit.SharedRead)

	// The board reader's own pool keeps its 1500 ms statement_timeout, so these
	// reads also bound the time of an early match, the oldest row and no row.
	reader, err := OpenPostgres(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	for _, want := range []struct {
		market, tf, version string
		id                  int64
	}{
		// n = 199997 is the last n with n % 7 = 0; its id is n + 1.
		{"kr", "1d", "synthetic", 199998},
		{"us", "1d", "synthetic-old", 1},
	} {
		snapshot, err := reader.ReadPatternStore(ctx, want.market, want.tf)
		if err != nil {
			t.Fatalf("%s %s: %v", want.market, want.tf, err)
		}
		if snapshot.Run.ID != want.id || snapshot.Run.DefinitionVersion != want.version {
			t.Errorf("%s %s latest run = %d %q, want %d %q", want.market, want.tf,
				snapshot.Run.ID, snapshot.Run.DefinitionVersion, want.id, want.version)
		}
	}
	if _, err := reader.ReadPatternChartEvidence(ctx, "us", "1h", "SYN", "double_top", "down"); err != nil {
		t.Fatalf("key without a run: %v", err)
	}
}
