package boarddata

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mgh3326/factortrail/internal/chartseries"
)

func TestPatternReadsPostgres(t *testing.T) {
	admin, dsn := publicMinuteFixtureDB(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`
		CREATE VIEW public.us_symbol_universe AS
		SELECT 'AAA'::text AS symbol, 'NASD'::text AS exchange,
		       (SELECT setting FROM pg_settings WHERE name = 'statement_timeout') AS name_kr,
		       ''::text AS name_en, true AS is_active, true AS is_common_stock;
		CREATE VIEW public.us_candles_1d AS
		SELECT t AS time, s AS symbol, 'NASD'::text AS exchange,
		       1 AS open, 4 AS high, 1 AS low, 3 AS close, 2 AS volume, 6 AS value,
		       'KIS'::text AS source
		FROM (VALUES ('AAA', timestamptz '2026-12-03 14:30Z'),
		             ('BBB', timestamptz '2026-12-04 14:30Z'),
		             ('AAA', timestamptz '2026-12-04 14:30Z')) AS bars(s,t);
	`)
	cfg, err := postgresConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	p := &Postgres{pool: pool}
	checkIdle := func() {
		t.Helper()
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		conn, err := pool.Acquire(probe)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		if state := conn.Conn().PgConn().TxStatus(); state != 'I' {
			t.Fatalf("transaction status = %c", state)
		}
		var timeout string
		if err := conn.QueryRow(probe, "SELECT setting FROM pg_settings WHERE name = 'statement_timeout'").Scan(&timeout); err != nil || timeout != "1500" {
			t.Fatalf("pool timeout = %q, err = %v", timeout, err)
		}
	}
	q := chartseries.Request{Market: "us", TF: "1d", From: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)}
	q.Until = q.From.AddDate(0, 0, 2)
	symbols := []string{"AAA", "BBB"}
	batch, err := p.ReadPatternDaily(ctx, q, symbols)
	if err != nil {
		t.Fatal(err)
	}
	checkIdle()
	for _, symbol := range symbols {
		q.Symbol = symbol
		chart, err := p.ReadChart(ctx, q)
		if err != nil || len(chart.Bars) == 0 {
			t.Fatalf("%s chart: %v, %v", symbol, chart.Bars, err)
		}
		if !reflect.DeepEqual(batch[symbol], chart.Bars) {
			t.Fatalf("%s batch = %+v, want %+v", symbol, batch[symbol], chart.Bars)
		}
	}
	universe, err := p.ReadPatternUniverse(ctx, "us")
	if err != nil || len(universe) != 1 || universe[0].Name != "3500" {
		t.Fatalf("universe = %+v, err = %v", universe, err)
	}
	checkIdle()
	// Install the delay only after the normal chart reads. PostgreSQL can
	// evaluate a view's sleep before filtering on the requested symbol.
	exec(`
		CREATE OR REPLACE VIEW public.us_candles_1d AS
		SELECT timestamptz '2026-12-04 14:30Z' AS time, 'SLOW'::text AS symbol, 'NASD'::text AS exchange,
		       1 AS open, 4 AS high, 1 AS low, 3 AS close, 2 AS volume, 6 AS value,
		       (SELECT setting FROM pg_settings WHERE name = 'statement_timeout') AS source
		FROM pg_sleep(1.8);
	`)
	slow, err := p.ReadPatternDaily(ctx, q, []string{"SLOW"})
	if err != nil || len(slow["SLOW"]) != 1 || slow["SLOW"][0].Source != "19000" {
		t.Fatalf("slow read = %+v, err = %v", slow, err)
	}
	checkIdle()
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := p.ReadPatternDaily(short, q, []string{"SLOW"}); err == nil || short.Err() == nil {
		t.Fatalf("expected cancelled read, got %v", err)
	}
	checkIdle()
	exec("DROP VIEW public.us_candles_1d")
	if _, err := p.ReadPatternUniverse(ctx, "us"); err == nil {
		t.Fatal("expected universe query error")
	}
	checkIdle()
	if _, err := p.ReadPatternDaily(ctx, q, symbols); err == nil {
		t.Fatal("expected daily query error")
	}
	checkIdle()
}
