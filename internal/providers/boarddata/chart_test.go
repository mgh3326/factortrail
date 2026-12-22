package boarddata

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mgh3326/factortrail/internal/chartseries"
)

// This fixture runs on CI's disposable PostgreSQL. The application connection
// acts as a reader and exercises the same role restriction as deployment.
func TestChartQueriesAndMissingGrantsPostgres(t *testing.T) {
	admin, dsn := publicMinuteFixtureDB(t)
	ctx := context.Background()
	role := pgx.Identifier{strings.TrimPrefix(admin.Config().Database, "ft_minutes_") + "_chart_reader"}.Sanitize()
	exec := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE ROLE " + role)
	t.Cleanup(func() {
		_, _ = admin.Exec(ctx, "DROP OWNED BY "+role)
		_, _ = admin.Exec(ctx, "DROP ROLE "+role)
	})
	exec(`
		CREATE SCHEMA research;
		CREATE TABLE research.kr_auction_minute_revisions (
		 time_utc timestamptz, symbol text, venue text, open numeric, high numeric,
		 low numeric, close numeric, volume numeric, value numeric, revised_at timestamptz
		);
		ALTER TABLE public.kr_candles_1d ADD open numeric, ADD high numeric, ADD low numeric,
		 ADD close numeric, ADD volume numeric, ADD source text;
		ALTER TABLE public.krx_official_daily ADD open_price numeric, ADD high_price numeric,
		 ADD low_price numeric, ADD volume numeric, ADD source text;
		CREATE TABLE public.us_candles_1d (time timestamptz, symbol text, exchange text,
		 open numeric, high numeric, low numeric, close numeric, volume numeric, source text);
		CREATE TABLE public.crypto_instruments (id int, venue text, venue_symbol text, product text);
		CREATE TABLE public.crypto_candles_1m (instrument_id int, time timestamptz, open numeric, high numeric,
		 low numeric, close numeric, base_volume numeric, source text, is_closed boolean);
		CREATE TABLE public.crypto_candles_1d (LIKE public.crypto_candles_1m);
		CREATE TABLE public.upbit_minute_collection_coverage
		 (market text, covered_from timestamptz, covered_until timestamptz, completed_at timestamptz);
		INSERT INTO public.crypto_instruments VALUES (1,'upbit','KRW-BTC','spot'), (2,'other','KRW-BTC','spot');
		INSERT INTO public.crypto_candles_1m VALUES
		 (1,'2026-12-04 00:00Z',1,3,1,2,0.110,'upbit_rest',true),
		 (1,'2026-12-04 00:05Z',2,4,2,3,0.127,'upbit_rest',true),
		 (1,'2026-12-04 00:59Z',99,99,99,99,99,'upbit_rest',false),
		 (2,'2026-12-04 00:59Z',99,99,99,99,99,'other',true);
		INSERT INTO public.crypto_candles_1d VALUES (1,'2026-12-04 00:00Z',1,4,1,3,5,'upbit',true);
		INSERT INTO public.upbit_minute_collection_coverage VALUES
		 ('KRW-BTC','2026-12-04 00:00Z','2026-12-04 00:30Z','2026-12-04 00:31Z'),
		 ('KRW-BTC','2026-12-04 00:30Z','2026-12-04 01:00Z','2026-12-04 01:01Z');
		INSERT INTO research.kr_auction_minute_revisions VALUES
		 ('2026-12-04 00:00Z','005930','KRX',100,105,99,104,12,1200,'2026-12-04 00:10Z');
		INSERT INTO public.kr_candles_1d (symbol,venue,time,open,high,low,close,volume,source) VALUES
		 ('005930','KRX','2026-12-04 00:00Z',99,101,98,100,5,'KIS'),
		 ('005930','NTX','2026-12-04 00:00Z',99,101,98,101,6,'KIS');
		INSERT INTO public.krx_official_daily VALUES ('005930',102,'2026-12-04',99,103,98,4,'KRX');
		INSERT INTO public.us_candles_1d VALUES ('2026-12-04 00:00Z','AAPL','NASD',1,4,1,3,2,'KIS');
	`)
	exec("GRANT USAGE ON SCHEMA public, research TO " + role)
	exec("GRANT SELECT ON public.kr_candles_1m_evidence, public.us_candles_1m_evidence, public.kr_candles_1d, public.krx_official_daily, public.us_candles_1d, public.crypto_candles_1m TO " + role)
	exec("GRANT SELECT (id, venue, venue_symbol) ON public.crypto_instruments TO " + role)
	cfg, err := postgresConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+role)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := &Postgres{pool: pool}
	from := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	read := func(market, symbol, tf string) chartseries.Result {
		t.Helper()
		out, err := db.ReadChart(ctx, chartseries.Request{Market: market, Symbol: symbol, TF: tf, From: from, Until: from.Add(24 * time.Hour), AsOf: from.Add(48 * time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	checkBar := func(out chartseries.Result, close string, why string, complete bool) {
		t.Helper()
		if len(out.Bars) != 1 || out.Bars[0].Close != close || out.Bars[0].Complete != complete ||
			(why != "" && !slices.Contains(out.Reasons, why)) {
			t.Fatalf("read = %+v, want close=%s reason=%s complete=%v", out, close, why, complete)
		}
	}
	checkBar(read("kr", "005930", "1h"), "100", "revisions_unavailable", false)
	checkBar(read("us", "AAPL", "1h"), "324.61", "", false)
	checkBar(read("crypto", "KRW-BTC", "1h"), "3", "coverage_unavailable", false)
	if daily := read("crypto", "KRW-BTC", "1d"); len(daily.Bars) != 0 || !slices.Contains(daily.Reasons, "daily_unavailable") {
		t.Fatalf("ungranted Upbit daily = %+v", daily)
	}
	exec("GRANT SELECT ON research.kr_auction_minute_revisions, public.upbit_minute_collection_coverage, public.crypto_candles_1d TO " + role)
	checkBar(read("kr", "005930", "1h"), "104", "", false)
	upbit := read("crypto", "KRW-BTC", "1h")
	checkBar(upbit, "3", "", true)
	if b := upbit.Bars[0]; b.Volume != "0.237" || b.Present != 2 || b.Expected != 60 {
		t.Errorf("Upbit aggregation = %+v", b)
	}
	checkBar(read("crypto", "KRW-BTC", "1d"), "3", "", true)
	checkBar(read("us", "AAPL", "1d"), "3", "", true)
	if kr := read("kr", "005930", "1d"); len(kr.Bars) != 2 || kr.Bars[0].Close != "102" || kr.Bars[1].Close != "101" {
		t.Errorf("reconciled KRX/NTX = %+v", kr)
	}
	// Exercise the narrower industry-only privileges documented in service.md.
	exec("REVOKE SELECT ON public.kr_candles_1d, public.krx_official_daily FROM " + role)
	exec("GRANT SELECT (time, symbol, venue, close) ON public.kr_candles_1d TO " + role)
	exec("GRANT SELECT (symbol, session_date, close_price) ON public.krx_official_daily TO " + role)
	if kr := read("kr", "005930", "1d"); len(kr.Bars) != 0 || !slices.Contains(kr.Reasons, "stored_unavailable") {
		t.Errorf("industry-only grants = %+v, want unavailable chart", kr)
	}
	exec("REVOKE SELECT ON public.us_candles_1m_evidence FROM " + role)
	if us := read("us", "AAPL", "1h"); len(us.Bars) != 0 || !slices.Contains(us.Reasons, "stored_unavailable") {
		t.Errorf("ungranted US minute = %+v, want unavailable chart", us)
	}

}

func TestChartPermissionErrorLeavesSeriesUnavailable(t *testing.T) {
	cfg, err := postgresConfig("postgres://reader:fixture@127.0.0.1/chart")
	if err != nil {
		t.Fatal(err)
	}
	// Fail before a network connection. CI separately runs the queries
	// against a PostgreSQL role with the chart grants revoked.
	cfg.BeforeConnect = func(context.Context, *pgx.ConnConfig) error {
		return &pgconn.PgError{Code: "42501"}
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := &Postgres{pool: pool}
	for _, market := range []string{"kr", "us", "crypto"} {
		for _, tf := range []string{"1h", "1d"} {
			if market == "crypto" && tf == "1d" {
				continue // tested separately for its existing daily message
			}
			t.Run(market+"/"+tf, func(t *testing.T) {
				result, err := db.ReadChart(context.Background(), chartseries.Request{Market: market, TF: tf})
				if err != nil || len(result.Bars) != 0 || !slices.Contains(result.Reasons, "stored_unavailable") {
					t.Errorf("result=%+v err=%v, want stored_unavailable with no bars", result, err)
				}
			})
		}
	}
}

func TestBinancePositioningStoredSnapshotsPostgres(t *testing.T) {
	admin, dsn := publicMinuteFixtureDB(t)
	ctx := context.Background()
	_, err := admin.Exec(ctx, `
CREATE TABLE public.crypto_insight_snapshots (
	symbol text, metric text, provider text, snapshot_at timestamptz,
	created_at timestamptz, updated_at timestamptz, value numeric, raw_payload jsonb
);
INSERT INTO public.crypto_insight_snapshots (symbol, metric, provider, snapshot_at, created_at, updated_at, value) VALUES
	('BTCUSDT','funding_rate','binance','2026-12-13 23:00Z','2026-12-13 23:01Z','2026-12-13 23:01Z',0.0003),
	('BTCUSDT','funding_rate','binance','2026-12-13 15:00Z','2026-12-13 15:01Z','2026-12-13 15:01Z',0.0001),
	('BTCUSDT','funding_settlement_rate','binance_settlement','2026-12-13 16:00Z','2026-12-13 16:01Z','2026-12-13 16:01Z',0.0002),
	('BTCUSDT','open_interest','binance_usdm','2026-12-13 16:00Z','2026-12-13 16:01Z','2026-12-13 16:01Z',1000),
	('BTCUSDT','open_interest','binance_usdm','2026-12-13 17:00Z','2026-12-13 17:01Z','2026-12-13 17:01Z',1234),
	('BTCUSDT','open_interest','binance_usdm','2026-12-13 18:00Z','2026-12-13 19:01Z','2026-12-13 19:01Z',8888),
	('ETHUSDT','open_interest','binance_usdm','2026-12-13 17:00Z','2026-12-13 17:01Z','2026-12-13 17:01Z',9999),
	('BTCUSDT','open_interest','other','2026-12-13 17:00Z','2026-12-13 17:01Z','2026-12-13 17:01Z',9999);
UPDATE public.crypto_insight_snapshots
SET raw_payload = '{"timing":{"first_available_at":"2026-12-13T17:00:30Z"}}'
WHERE symbol = 'BTCUSDT' AND provider = 'binance_usdm' AND value = 1234;
`)
	if err != nil {
		t.Fatal(err)
	}
	db, err := OpenPostgres(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, tc := range []struct {
		name, cutoff, funding string
		fundingMetric         string
		openInterest          bool
		live                  bool
	}{
		{name: "before any observation", cutoff: "2026-12-13T14:59:59Z"},
		{name: "settlement not received", cutoff: "2026-12-13T16:00:00Z", funding: "0.0001", fundingMetric: "funding_rate"},
		{name: "OI storage receipt still in future", cutoff: "2026-12-13T17:00:45Z", funding: "0.0002", fundingMetric: "funding_settlement_rate"},
		{name: "OI exactly at limit", cutoff: "2026-12-13T17:15:00Z", funding: "0.0002", fundingMetric: "funding_settlement_rate", openInterest: true},
		{name: "OI one second past limit", cutoff: "2026-12-13T17:15:01Z", funding: "0.0002", fundingMetric: "funding_settlement_rate"},
		{name: "newer OI not received", cutoff: "2026-12-13T18:00:00Z", funding: "0.0002", fundingMetric: "funding_settlement_rate"},
		{name: "settlement exactly at limit beats newer premium", cutoff: "2026-12-14T01:00:00Z", funding: "0.0002", fundingMetric: "funding_settlement_rate"},
		{name: "settlement one second past limit", cutoff: "2026-12-14T01:00:01Z", funding: "0.0003", fundingMetric: "funding_rate"},
		{name: "premium exactly at limit", cutoff: "2026-12-14T08:00:00Z", funding: "0.0003", fundingMetric: "funding_rate"},
		{name: "premium one second past limit", cutoff: "2026-12-14T08:00:01Z"},
		{name: "live fresh premium beats stale settlement", cutoff: "2026-12-14T01:00:01Z", funding: "0.0003", fundingMetric: "funding_rate", live: true},
		{name: "live keeps latest stale observations", cutoff: "2026-12-14T08:00:01Z", funding: "0.0003", fundingMetric: "funding_rate", live: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cutoff, err := time.Parse(time.RFC3339, tc.cutoff)
			if err != nil {
				t.Fatal(err)
			}
			open := cutoff.Add(-time.Hour)
			if tc.live {
				open = time.Unix(0, 0).UTC()
			}
			points, err := db.BinancePositioning(ctx, "BTCUSDT", []time.Time{open}, []time.Time{cutoff})
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]string{}
			if tc.funding != "" {
				want[tc.fundingMetric] = tc.funding
			}
			if tc.openInterest {
				want["open_interest"] = "1234"
			}
			if tc.live {
				want["open_interest"] = "8888"
			}
			if len(points) != len(want) {
				t.Fatalf("points = %+v, want %v", points, want)
			}
			for _, point := range points {
				if point.BarTime != open.Unix() || point.Value != want[point.Metric] {
					t.Fatalf("unexpected point %+v, want bar %s and %v", point, open, want)
				}
				delete(want, point.Metric)
				if tc.openInterest && point.Metric == "open_interest" &&
					(point.Event.UTC().Format(time.RFC3339) != "2026-12-13T17:00:00Z" ||
						point.Received.UTC().Format(time.RFC3339) != "2026-12-13T17:00:30Z") {
					t.Fatalf("unexpected OI timestamps: %+v", point)
				}
			}
		})
	}
}

func TestStoredChartAggregatesJournalTimeframes(t *testing.T) {
	start := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	var rows []chartseries.Row
	for i := range 5 * 60 {
		rows = append(rows, chartseries.Row{At: start.Add(time.Duration(i) * time.Minute),
			Venue: "binance", Open: "10", High: "12", Low: "9", Close: "11"})
	}
	for _, tc := range []struct {
		tf   string
		step time.Duration
		want int
	}{{"15m", 15 * time.Minute, 17}, {"1h", time.Hour, 4}, {"4h", 4 * time.Hour, 1}} {
		t.Run(tc.tf, func(t *testing.T) {
			cutoff := start.Add(4*time.Hour + 20*time.Minute)
			q := chartseries.Request{Market: "crypto", TF: tc.tf, From: start, Until: cutoff, AsOf: cutoff}
			bars := aggregateStored(q, chartseries.Result{}, rows).Bars
			if len(bars) != tc.want || !bars[0].End.Equal(start.Add(tc.step)) || !bars[0].Complete ||
				bars[len(bars)-1].End.After(cutoff) {
				t.Fatalf("expected %d complete %s bars before %s, got %+v", tc.want, tc.tf, cutoff, bars)
			}
		})
	}
}

func TestBinanceJournalStoredQueriesUseSpotProvenance(t *testing.T) {
	for _, tc := range []struct{ query, writer string }{
		{binanceChartMinuteQuery, "binance_rest_1m"},
		{binanceChartDailyQuery, "binance_rest_1d"},
	} {
		if !strings.Contains(tc.query, "'"+tc.writer+"'") {
			t.Errorf("stored query does not filter to %s", tc.writer)
		}
	}
}

func TestBinanceJournalStoredMinuteKeepsBothSpotWriters(t *testing.T) {
	if !strings.Contains(binanceChartMinuteQuery, "c.source IN ('binance_sdk_ws', 'binance_rest_1m')") {
		t.Fatal("minute query must select both spot candle writers")
	}
}

func TestBinanceJournalStoredReadsExcludeFuturesPostgres(t *testing.T) {
	admin, dsn := publicMinuteFixtureDB(t)
	ctx := context.Background()
	if _, err := admin.Exec(ctx, `
		CREATE TABLE public.crypto_instruments (id int, venue text, venue_symbol text, product text);
		CREATE TABLE public.crypto_candles_1m (instrument_id int, time timestamptz, open numeric,
		 high numeric, low numeric, close numeric, base_volume numeric, source text, is_closed boolean);
		CREATE TABLE public.crypto_candles_1d (LIKE public.crypto_candles_1m);
		INSERT INTO public.crypto_instruments VALUES
		  (1,'binance','BTCUSDT','spot'), (2,'binance','BTCUSDT','futures');
		INSERT INTO public.crypto_candles_1m VALUES
		  (2,'2026-12-04 00:00Z',100,120,90,110,1,'binance_usdm_ws',true);
		INSERT INTO public.crypto_candles_1m
		  SELECT 1, stamp, 10, CASE WHEN stamp < '2026-12-04 00:07Z' THEN 13 ELSE 12 END, 9, 11, 1,
		         CASE WHEN stamp < '2026-12-04 00:07Z' THEN 'binance_sdk_ws' ELSE 'binance_rest_1m' END, true
		  FROM generate_series('2026-12-04 00:00Z'::timestamptz, '2026-12-04 00:14Z', interval '1 minute') stamp;
		INSERT INTO public.crypto_candles_1d VALUES
		  (1,'2026-12-04 00:00Z',10,12,9,11,1,'binance_rest_1d',true),
		  (2,'2026-12-04 00:00Z',100,120,90,110,1,'futures_fixture',true);`); err != nil {
		t.Fatal(err)
	}
	role := pgx.Identifier{strings.TrimPrefix(admin.Config().Database, "ft_minutes_") + "_binance_chart_reader"}.Sanitize()
	for _, sql := range []string{
		"CREATE ROLE " + role,
		"GRANT USAGE ON SCHEMA public TO " + role,
		"GRANT SELECT (id, venue, venue_symbol) ON public.crypto_instruments TO " + role,
		"GRANT SELECT ON public.crypto_candles_1m, public.crypto_candles_1d TO " + role,
	} {
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(ctx, "DROP OWNED BY "+role)
		_, _ = admin.Exec(ctx, "DROP ROLE "+role)
	})
	cfg, err := postgresConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+role)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := &Postgres{pool: pool}
	from := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	until := from.AddDate(0, 0, 1)
	for _, tf := range []string{"15m", "1d"} {
		out, err := db.ReadChart(ctx, chartseries.Request{Market: "binance", Symbol: "BTCUSDT", TF: tf, From: from, Until: until, AsOf: until})
		high := "12"
		if tf == "15m" {
			high = "13"
		}
		if err != nil || len(out.Bars) != 1 || out.Bars[0].High != high || out.Bars[0].Close != "11" || !out.Bars[0].Complete {
			t.Errorf("%s: expected only spot prices, got %+v, %v", tf, out.Bars, err)
		}
	}
}
