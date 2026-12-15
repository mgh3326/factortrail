package boarddata

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/chartseries"
)

func TestStoredDiamondVolumeWindowAndMeans(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	breakout := start.AddDate(0, 0, 9)
	event := board.PatternEvent{
		Kind: chartseries.PatternDiamondTop, StartAt: start, BreakoutAt: &breakout,
		Anchors: []byte(`{"upper_apex_date":"2026-12-04T00:00:00+00:00","lower_apex_date":"2026-12-06T00:00:00+00:00"}`),
	}
	apex, ok := storedDiamondApex(event)
	if !ok || !apex.Equal(start.AddDate(0, 0, 5)) {
		t.Fatalf("stored volume split = %v, %v", apex, ok)
	}
	breakout = apex
	if _, ok := storedDiamondApex(event); ok {
		t.Fatal("accepted an apex on the breakout")
	}
	expansion, contraction, last := "42", "20", "9"
	if got := chartseries.DiamondVolumeLabel(diamondVolumeMean(&expansion, 6), diamondVolumeMean(&contraction, 3), diamondVolumeMean(&last, 1)); got != chartseries.DiamondVolumeSequence {
		t.Fatalf("volume label = %q", got)
	}
	if got := chartseries.DiamondVolumeLabel(diamondVolumeMean(&expansion, 6), diamondVolumeMean(nil, 3), diamondVolumeMean(&last, 1)); got != chartseries.DiamondVolumeUnknown {
		t.Fatalf("missing phase label = %q", got)
	}
}

// The board reader has SELECT on id, venue and venue_symbol only. Daily
// candle provenance identifies the known spot streams using granted columns.
func TestStoredDiamondCryptoVolumeUsesGrantedSpotSources(t *testing.T) {
	for _, market := range []string{"upbit", "binance"} {
		sql := diamondDailyVolumeSources[market]
		if strings.Contains(sql, "i.product") {
			t.Errorf("%s query references crypto_instruments.product, outside the board reader grant", market)
		}
		for _, clause := range []string{"c.source", "'upbit'", "'binance_rest_1d'"} {
			if !strings.Contains(sql, clause) {
				t.Errorf("%s spot provenance missing %q", market, clause)
			}
		}
	}
}

func TestStoredDiamondCryptoVolumeUnderBoardGrantsPostgres(t *testing.T) {
	admin, dsn := publicMinuteFixtureDB(t)
	ctx := context.Background()
	role := pgx.Identifier{strings.TrimPrefix(admin.Config().Database, "ft_minutes_") + "_diamond_reader"}.Sanitize()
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
		CREATE TABLE public.crypto_instruments (id bigint, venue text, venue_symbol text, product text);
		CREATE TABLE public.crypto_candles_1d
		    (instrument_id bigint, time timestamptz, base_volume numeric, is_closed boolean, source text);
		INSERT INTO public.crypto_instruments VALUES
		    (1, 'upbit', 'KRW-BTC', 'spot'),
		    (2, 'binance', 'BTCUSDT', 'spot'),
		    (3, 'binance', 'BTCUSDT', 'futures');
		INSERT INTO public.crypto_candles_1d VALUES
		    (1, '2026-12-01 00:00Z', 30, true, 'upbit'), (2, '2026-12-01 00:00Z', 30, true, 'binance_rest_1d'),
		    (1, '2026-12-02 00:00Z', 30, true, 'upbit'), (2, '2026-12-02 00:00Z', 30, true, 'binance_rest_1d'),
		    (1, '2026-12-03 00:00Z', 10, true, 'upbit'), (2, '2026-12-03 00:00Z', 10, true, 'binance_rest_1d'),
		    (1, '2026-12-04 00:00Z', 25, true, 'upbit'), (2, '2026-12-04 00:00Z', 25, true, 'binance_rest_1d'),
		    (3, '2026-12-01 00:00Z', 500, true, 'futures_fixture'),
		    (3, '2026-12-04 00:00Z', 500, true, 'futures_fixture');
	`)
	exec("GRANT USAGE ON SCHEMA public TO " + role)
	exec("GRANT SELECT ON public.crypto_candles_1d TO " + role)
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
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	breakout := start.AddDate(0, 0, 3)
	for _, tc := range []struct{ market, symbol string }{{"upbit", "KRW-BTC"}, {"binance", "BTCUSDT"}} {
		events := []board.PatternEvent{{Symbol: tc.symbol, Kind: chartseries.PatternDiamondTop,
			StartAt: start, BreakoutAt: &breakout,
			Anchors: []byte(`{"upper_apex_date":"2026-12-02T00:00:00Z","lower_apex_date":"2026-12-02T00:00:00Z"}`),
		}}
		if err := db.readDiamondDailyVolume(ctx, tc.market, events); err != nil {
			t.Fatal(err)
		}
		if got := events[0].DiamondVolumeLabel; got != chartseries.DiamondVolumeSequence {
			t.Errorf("%s label under board grants = %q", tc.market, got)
		}
	}
}
