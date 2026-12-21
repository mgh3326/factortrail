package barlab

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestDecodeJSONKeepsExactJSONDecimal(t *testing.T) {
	var got struct {
		Values map[string]any `json:"values"`
	}
	if err := decodeJSON([]byte(`{"values":{"unscaled":1.2300,"text":"1.2300"}}`), &got); err != nil {
		t.Fatal(err)
	}
	if got.Values["unscaled"] != json.Number("1.2300") || got.Values["text"] != "1.2300" {
		t.Fatalf("values = %#v", got.Values)
	}
}

func TestPostgresConfigIsReadOnlyAndBounded(t *testing.T) {
	cfg, err := postgresConfig("postgres://reader:synthetic@db.example.test/barlab?sslmode=require")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] != "on" || cfg.ConnConfig.RuntimeParams["statement_timeout"] != "14000" {
		t.Fatalf("runtime params = %#v", cfg.ConnConfig.RuntimeParams)
	}
	if cfg.MaxConns != 4 || cfg.ConnConfig.ConnectTimeout != timeout {
		t.Fatalf("pool bounds = %d/%s", cfg.MaxConns, cfg.ConnConfig.ConnectTimeout)
	}
	for _, dsn := range []string{"postgres://reader@db.example.test/barlab?options=-c+search_path%3Dpublic", "postgres://reader@db.example.test/barlab#fragment", "postgres://reader@db.example.test/barlab?host=other"} {
		if _, err := postgresConfig(dsn); err == nil {
			t.Errorf("accepted unsafe DSN query/fragment")
		}
	}
}

func TestPoolConfigSelectsFixtureDatabase(t *testing.T) {
	for _, adminDSN := range []string{
		"postgres://reader:synthetic@db.example.test/admin?sslmode=require",
		"postgresql://reader:synthetic@db.example.test/admin?sslmode=verify-full",
	} {
		got, err := databaseConfig(adminDSN, "ft_barlab_fixture")
		if err != nil {
			t.Fatal(err)
		}
		if got.ConnConfig.Database != "ft_barlab_fixture" {
			t.Fatalf("database = %q", got.ConnConfig.Database)
		}
	}
}

// The repository CI supplies FACTORTRAIL_TEST_POSTGRES_DSN. This test creates
// an isolated disposable database there; local runs skip instead of starting a
// PostgreSQL server.
func TestDatabaseViewsMatchATFixtures(t *testing.T) {
	adminDSN := os.Getenv("FACTORTRAIL_TEST_POSTGRES_DSN")
	if adminDSN == "" {
		t.Skip("FACTORTRAIL_TEST_POSTGRES_DSN is not set; database fixture runs in CI")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatal("connect to configured test database")
	}
	defer admin.Close(ctx)
	var random [8]byte
	if _, err = rand.Read(random[:]); err != nil {
		t.Fatal("create isolated database name")
	}
	dbName := "ft_barlab_" + hex.EncodeToString(random[:])
	safeName := pgx.Identifier{dbName}.Sanitize()
	if _, err = admin.Exec(ctx, "CREATE DATABASE "+safeName); err != nil {
		t.Fatal("create isolated fixture database")
	}
	defer func() { _, _ = admin.Exec(context.Background(), "DROP DATABASE "+safeName+" WITH (FORCE)") }()
	fixtureConnConfig, err := pgx.ParseConfig(adminDSN)
	if err != nil {
		t.Fatal("parse test database connection")
	}
	fixtureConnConfig.Database = dbName
	conn, err := pgx.ConnectConfig(ctx, fixtureConnConfig)
	if err != nil {
		t.Fatal("connect to isolated fixture database")
	}
	ddl := []string{
		`CREATE SCHEMA review`,
		`CREATE TABLE public.kr_signal_runs(id bigint PRIMARY KEY,session_date date,computed_at timestamptz,input_basis_at timestamptz,last_good_receipt_at timestamptz,definition_versions jsonb,backfilled boolean,universe_basis text,counts jsonb)`,
		`CREATE TABLE public.kr_signal_events(id bigint PRIMARY KEY,session_date date,signal text,stage text,definition_version text,signal_values jsonb,first_captured_at timestamptz,run_id bigint,backfilled boolean,symbol text)`,
		`CREATE TABLE public.kr_symbol_universe(symbol text PRIMARY KEY,name text,exchange text)`,
		`CREATE TABLE review.candidate_scoring_runs(id bigint PRIMARY KEY,market text,cutoff_at timestamptz,stored_at timestamptz,payload jsonb)`,
		`CREATE TABLE public.kr_swing_signals(id bigint PRIMARY KEY,rule_version text,session_date date,symbol text,grp text,display_only boolean,close numeric,conditions jsonb,capture_time timestamptz,capture_source text,first_enterable_at timestamptz,universe_basis text)`,
		`CREATE TABLE public.kr_swing_outcomes(signal_id bigint,kind text,horizon integer,fill_status text,entry_session date,entry_price numeric,exit_session date,net_return numeric,mfe numeric,mae numeric,touch_result text,touch_session date)`,
		`CREATE TABLE public.kr_screener_runs(id uuid,preset_id text,preset_version int,session_date date,computed_at timestamptz,cutoff timestamptz,input_basis jsonb,status text,checked int,passed int,undeterminable_symbols int,undeterminable jsonb,missing_metrics jsonb,caveats jsonb)`,
		`CREATE TABLE public.kr_screener_rows(run_id uuid,symbol text,rank int,metric_values jsonb)`,
		`CREATE TABLE public.kr_grade_runs(id uuid,definition_version text,session_date date,computed_at timestamptz,cutoff timestamptz,input_basis jsonb,row_count int)`,
		`CREATE TABLE public.kr_grade_rows(run_id uuid,symbol text,sector text,points jsonb,letters jsonb,missing_inputs jsonb,reasons jsonb)`,
		`CREATE TABLE public.kr_market_temperature(session_date date,long_trend float8,short_trend float8,rising_share float8,near_high float8,overheat_minus_oversold float8,counts jsonb,composite float8,composite_basis text,definition_version text,computed_at timestamptz,input_basis_at timestamptz,backfilled boolean)`,
		`CREATE TABLE public.technical_rating(market text,symbol text,listing text,session_date date,definition_version text,input_basis_at timestamptz,computed_at timestamptz,rating_all float8,rating_ma float8,rating_other float8)`,
		`INSERT INTO public.kr_signal_runs VALUES(1,'2026-12-11','2026-12-11 06:00Z','2026-12-11 05:59Z','2026-12-11 05:58Z','{"high52":"v1"}',false,'fixture','{"high52":{"checked":1,"signaled":{"near":1},"undeterminable":{}}}')`,
		`INSERT INTO public.kr_signal_events VALUES(1,'2026-12-11','high52','near','v1','{"close":"70000.0000","pct":0.1250}','2026-12-11 06:00Z',1,false,'005930')`,
		`INSERT INTO public.kr_symbol_universe VALUES('005930','Samsung','KOSPI')`,
		`INSERT INTO review.candidate_scoring_runs VALUES(1,'kr','2026-12-11 06:01Z','2026-12-11 06:02Z','{"buy":[{"symbol":"005930","rank":1}],"sell":[]}')`,
		`INSERT INTO public.kr_swing_signals VALUES(1,'kr-swing-200d-v1','2026-12-11','005930','A',false,70000.0000,'{"prior_high":"69999.00"}','2026-12-11 06:00Z','krx_official_daily','2026-12-12 00:00Z','fixture')`,
		`INSERT INTO public.kr_swing_outcomes VALUES(1,'horizon',1,'filled','2026-12-12',70010.00,'2026-12-12',0.0123,0.0300,-0.0100,NULL,NULL)`,
		`INSERT INTO public.kr_swing_outcomes VALUES(1,'first_touch',20,'filled','2026-12-12',70010.00,NULL,NULL,0.1200,-0.0200,'target','2026-12-17')`,
		`INSERT INTO public.kr_screener_runs VALUES('00000000-0000-0000-0000-000000000001','fixture',1,'2026-12-11','2026-12-11 06:00Z','2026-12-11 05:59Z','{}','computed',1,1,0,'{}','[]','{}')`,
		`INSERT INTO public.kr_screener_rows VALUES('00000000-0000-0000-0000-000000000001','005930',1,'{"market_cap":"123456789.0001","per":12.20}')`,
		`INSERT INTO public.kr_grade_runs VALUES('00000000-0000-0000-0000-000000000002','v1','2026-12-11','2026-12-11 06:00Z','2026-12-11 05:59Z','{}',1)`,
		`INSERT INTO public.kr_grade_rows VALUES('00000000-0000-0000-0000-000000000002','005930','semiconductor','{"quality":0.7500}','{"quality":"A"}','{}','{}')`,
		`INSERT INTO public.kr_market_temperature VALUES('2026-12-11',71.25,54.3,51.2,40.1,4,'{}',62.5000,'inferred_equal_weight','v1','2026-12-11 06:00Z','2026-12-11 05:59Z',false)`,
		`INSERT INTO public.technical_rating VALUES('kr','005930','KRX','2026-12-11','technical-rating/v0','2026-12-11 05:58Z','2026-12-11 05:59Z',0.1000,0.1000,0.1000)`,
		`INSERT INTO public.technical_rating VALUES('kr','005930','KRX','2026-12-11','technical-rating/v1','2026-12-11 05:59Z','2026-12-11 06:00Z',0.7500,0.5000,1.0000)`,
	}
	for _, q := range ddl {
		if _, err = conn.Exec(ctx, q); err != nil {
			conn.Close(ctx)
			t.Fatalf("prepare barlab fixture database: %v", err)
		}
	}
	if err = conn.Close(ctx); err != nil {
		t.Fatal("close fixture setup connection")
	}
	readerConfig, err := databaseConfig(adminDSN, dbName)
	if err != nil {
		t.Fatal("parse reader configuration")
	}
	r, err := openWithConfig(ctx, readerConfig)
	if err != nil {
		t.Fatal("open direct barlab fixture reader")
	}
	defer r.Close()
	if err := r.Check(ctx); err != nil {
		t.Fatalf("barlab startup readiness check: %v", err)
	}
	compare := func(name string, got any, want string) {
		t.Helper()
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatalf("%s: marshal view", name)
		}
		if !sameJSON(raw, []byte(want)) {
			t.Fatalf("%s view differs from AT fixture: got %s want %s", name, raw, want)
		}
	}
	page, err := r.KRSignals(ctx, "2026-12-11", "", 0)
	if err != nil {
		t.Fatal("read fixture signals")
	}
	compare("signals", page, `{"schema_version":"kr-signals/v1","session_date":"2026-12-11","run":{"input_basis_at":"2026-12-11T05:59:00Z","last_good_receipt_at":"2026-12-11T05:58:00Z","counts":{"high52":{"checked":1,"signaled":{"near":1},"undeterminable":{}},"vol":{"checked":0,"signaled":null,"undeterminable":null},"rs":{"checked":0,"signaled":null,"undeterminable":null}}},"candidate_scoring_run":{"cutoff_at":"2026-12-11T06:01:00Z"},"total":1,"signals":[{"symbol":"005930","name":"Samsung","signal":"high52","stage":"near","values":{"close":"70000.0000","pct":0.1250},"first_captured_at":"2026-12-11T06:00:00Z","candidate":{"in_latest_run":true}}]}`)
	swing, err := r.KRSwingSignals(ctx, "2026-12-11")
	if err != nil {
		t.Fatal("read fixture swing results")
	}
	compare("swing", swing, `{"schema_version":"kr-swing-signals/v1","session_date":"2026-12-11","signals":[{"signal_id":1,"rule_version":"kr-swing-200d-v1","session_date":"2026-12-11","symbol":"005930","group":"A","display_only":false,"close":"70000.0000","conditions":{"breakout":null,"aligned":null,"value_ok":null,"prior_high":"69999.00","sma20":null,"sma60":null,"sma120":null,"median_value_krw":null,"relative_strength_20":null},"capture_time":"2026-12-11T06:00:00Z","capture_source":"krx_official_daily","first_enterable_at":"2026-12-12T00:00:00Z","universe_basis":"fixture","status":"completed","outcomes":[{"kind":"first_touch","horizon":20,"fill_status":"filled","entry_session":"2026-12-12","entry_price":"70010.00","exit_session":null,"net_return":null,"mfe":"0.1200","mae":"-0.0200","touch_result":"target","touch_session":"2026-12-17"},{"kind":"horizon","horizon":1,"fill_status":"filled","entry_session":"2026-12-12","entry_price":"70010.00","exit_session":"2026-12-12","net_return":"0.0123","mfe":"0.0300","mae":"-0.0100","touch_result":null,"touch_session":null}]}]}`)
	screener, err := r.ScreenerRuns(ctx, "fixture", "2026-12-11")
	if err != nil {
		t.Fatal("read fixture screener")
	}
	compare("screener", screener, `{"schema_version":"kr-screener/v1","preset":"fixture","session_date":"2026-12-11","input_freshness":{},"runs":[{"id":"00000000-0000-0000-0000-000000000001","preset_id":"fixture","version":1,"session_date":"2026-12-11","computed_at":"2026-12-11T06:00:00+00:00","cutoff":"2026-12-11T05:59:00+00:00","input_basis":{},"status":"computed","checked":1,"passed":1,"undeterminable_symbols":0,"undeterminable":{},"missing_metrics":[],"caveats":{},"rows":[{"symbol":"005930","rank":1,"metric_values":{"market_cap":"123456789.0001","per":12.20}}]}]}`)
	grades, err := r.Grades(ctx, "2026-12-11")
	if err != nil {
		t.Fatal("read fixture grades")
	}
	compare("grades", grades, `{"schema_version":"kr-grades/v1","session_date":"2026-12-11","input_freshness":{},"run":{"id":"00000000-0000-0000-0000-000000000002","definition_version":"v1","session_date":"2026-12-11","computed_at":"2026-12-11T06:00:00+00:00","cutoff":"2026-12-11T05:59:00+00:00","input_basis":{},"row_count":1,"rows":[{"symbol":"005930","sector":"semiconductor","points":{"quality":0.7500},"letters":{"quality":"A"},"missing_inputs":{},"reasons":{}}]}}`)
	temps, err := r.MarketTemperatures(ctx, "2026-12-11", "2026-12-11")
	if err != nil {
		t.Fatal("read fixture temperatures")
	}
	compare("temperature", temps, `{"schema_version":"kr-market-temperature/v1","sessions":[{"session_date":"2026-12-11","long_trend":71.25,"short_trend":54.3,"rising_share":51.2,"near_high":40.1,"overheat_minus_oversold":4,"counts":{},"composite":62.5,"composite_basis":"inferred_equal_weight","definition_version":"v1","computed_at":"2026-12-11T06:00:00+00:00","input_basis_at":"2026-12-11T05:59:00+00:00","backfilled":false}]}`)
	ratings, err := r.TechnicalRatings(ctx, "2026-12-11")
	if err != nil {
		t.Fatal("read fixture ratings")
	}
	compare("technical rating", ratings, `{"schema_version":"technical-rating/v1","ratings":[{"symbol":"005930","listing":"KRX","rating_all":0.75,"rating_ma":0.5,"rating_other":1}]}`)
}

func sameJSON(a, b []byte) bool {
	var x, y any
	da := json.NewDecoder(strings.NewReader(string(a)))
	da.UseNumber()
	db := json.NewDecoder(strings.NewReader(string(b)))
	db.UseNumber()
	return da.Decode(&x) == nil && db.Decode(&y) == nil && reflect.DeepEqual(x, y)
}

// Compile-time shape checks keep every direct reader interchangeable with the
// existing board and signal surfaces.
var _ interface {
	KRSignals(context.Context, string, string, int) (autotrader.KRSignalPage, error)
} = (*Reader)(nil)
