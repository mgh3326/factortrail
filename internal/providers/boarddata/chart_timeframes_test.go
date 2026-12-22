package boarddata

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mgh3326/factortrail/internal/chartseries"
)

// Stored 4h bars follow the session grid; stored 12h bars are folded from 1h
// bars after coverage has said which hours are complete.
func TestStoredFourAndTwelveHourBars(t *testing.T) {
	from := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	var rows []chartseries.Row
	for hour := range 24 {
		rows = append(rows, chartseries.Row{At: from.Add(time.Duration(hour) * time.Hour), Venue: "upbit",
			Open: "1", High: "3", Low: "1", Close: "2", Volume: "1"})
	}
	request := func(tf string) chartseries.Request {
		return chartseries.Request{Market: "crypto", Symbol: "KRW-BTC", TF: tf, From: from, Until: from.Add(24 * time.Hour), AsOf: from.Add(48 * time.Hour)}
	}
	four := aggregateStored(request("4h"), chartseries.Result{}, rows)
	if len(four.Bars) != 6 || four.Bars[1].At != from.Add(4*time.Hour) || four.Bars[1].End != from.Add(8*time.Hour) {
		t.Fatalf("4h bars = %+v", four.Bars)
	}

	q := request("12h")
	// Coverage proves every minute of the day but one hour of the afternoon.
	for _, gap := range []bool{false, true} {
		spans := []chartseries.Span{{From: from, Until: from.Add(24 * time.Hour)}}
		if gap {
			spans = []chartseries.Span{{From: from, Until: from.Add(15 * time.Hour)}, {From: from.Add(16 * time.Hour), Until: from.Add(24 * time.Hour)}}
		}
		hours := aggregateStored(q, chartseries.Result{}, rows)
		chartseries.ApplyUpbitCoverage(hours.Bars, spans)
		got := foldStored(q, hours, spans, time.Time{}).Bars
		want := 2
		if gap {
			want = 1
		}
		if len(got) != want || got[0].At != from || got[0].End != from.Add(12*time.Hour) {
			t.Fatalf("gap=%v: 12h bars = %+v", gap, got)
		}
	}
	if hours := aggregateStored(request("1h"), chartseries.Result{}, rows); len(foldStored(request("1h"), hours, nil, time.Time{}).Bars) != 24 {
		t.Fatal("1h bars must not be folded")
	}
}

func TestStoredIntradayReadsPostgres(t *testing.T) {
	admin, dsn := publicMinuteFixtureDB(t)
	ctx := context.Background()
	if _, err := admin.Exec(ctx, `
		CREATE TABLE public.crypto_instruments (id int, venue text, venue_symbol text, product text);
		CREATE TABLE public.crypto_candles_1m (instrument_id int, time timestamptz, open numeric, high numeric,
		 low numeric, close numeric, base_volume numeric, source text, is_closed boolean);
		CREATE TABLE public.upbit_minute_collection_coverage
		 (market text, covered_from timestamptz, covered_until timestamptz, completed_at timestamptz);
		INSERT INTO public.crypto_instruments VALUES (1,'upbit','KRW-BTC','spot'), (2,'upbit','KRW-ETH','spot');
		INSERT INTO public.crypto_candles_1m
		 SELECT 1, t, 1, 3, 1, 2, 1, 'upbit_rest', true
		 FROM generate_series('2026-12-04 00:00Z'::timestamptz, '2026-12-04 23:00Z', interval '1 hour') t;
		INSERT INTO public.crypto_candles_1m
		 SELECT 2, '2026-12-04 00:15Z'::timestamptz + i * interval '1 minute',
		  2, 4 + i, 1, 3 + i, 0.5, 'upbit_rest', true
		 FROM generate_series(0, 29) i WHERE i <> 20;
		INSERT INTO public.upbit_minute_collection_coverage VALUES
		 ('KRW-BTC','2026-12-04 00:00Z','2026-12-05 00:00Z','2026-12-05 00:01Z')`); err != nil {
		t.Fatal(err)
	}
	cfg, err := postgresConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := &Postgres{pool: pool}
	from := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	for tf, want := range map[string]int{"4h": 6, "12h": 2} {
		out, err := db.ReadChart(ctx, chartseries.Request{Market: "crypto", Symbol: "KRW-BTC", TF: tf,
			From: from, Until: from.Add(24 * time.Hour), AsOf: from.Add(48 * time.Hour)})
		if err != nil || len(out.Bars) != want || !out.Bars[0].Complete {
			t.Fatalf("%s read = %+v, %v", tf, out, err)
		}
	}
	request := chartseries.Request{Market: "crypto", Symbol: "KRW-ETH", TF: "15m",
		From: from, Until: from.Add(time.Hour), AsOf: from.Add(time.Hour)}
	// The journal requests stored evidence without the complete-only filter.
	journal, err := db.ReadChart(ctx, request)
	if err != nil || len(journal.Bars) != 2 || journal.Bars[1].Complete || journal.Bars[1].Present != 14 {
		t.Fatalf("journal evidence = %+v, %v", journal, err)
	}
	request.CompleteOnly = true
	fifteen, err := db.ReadChart(ctx, request)
	if err != nil || len(fifteen.Bars) != 1 {
		t.Fatalf("15m read = %+v, %v", fifteen, err)
	}
	bar := fifteen.Bars[0]
	if !bar.At.Equal(from.Add(15*time.Minute)) || !bar.End.Equal(from.Add(30*time.Minute)) ||
		!bar.Complete || bar.Open != "2" || bar.High != "18" || bar.Low != "1" || bar.Close != "17" || bar.Volume != "7.5" {
		t.Fatalf("stored 15m bar = %+v", bar)
	}
	if _, err := db.ReadChart(ctx, chartseries.Request{Market: "kr", Symbol: "005930", TF: "12h",
		From: from, Until: from.Add(24 * time.Hour), AsOf: from.Add(48 * time.Hour)}); err == nil {
		t.Fatal("12h is for crypto only")
	}
}
