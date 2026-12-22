package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/criterionresults"
	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/boarddata"
)

func TestMockBackendForSelectsDBWithPool(t *testing.T) {
	db := &boarddata.Postgres{}
	for name, tc := range map[string]struct {
		cfg  config.Config
		db   *boarddata.Postgres
		want bool
	}{
		"retro db with pool":    {config.Config{Profile: "retro", AutoTraderReads: "db"}, db, true},
		"retro http rollback":   {config.Config{Profile: "retro", AutoTraderReads: "http"}, db, false},
		"retro db without pool": {config.Config{Profile: "retro", AutoTraderReads: "db"}, nil, false},
		"board db with pool":    {config.Config{Profile: config.BoardProfile, AutoTraderReads: "db"}, db, true},
		"board http rollback":   {config.Config{Profile: config.BoardProfile, AutoTraderReads: "http"}, db, false},
		"retro empty switch":    {config.Config{Profile: "retro"}, db, false},
	} {
		t.Run(name, func(t *testing.T) {
			got := mockBackendFor(tc.cfg, tc.db)
			if (got != nil) != tc.want {
				t.Fatalf("mockBackendFor = %v, want selected=%v", got, tc.want)
			}
			if tc.want && got != tc.db {
				t.Fatalf("mockBackendFor = %T, want the shared PostgreSQL reader", got)
			}
		})
	}
}

func TestOpenRetroMockPostgresSelectsOnlyRetroDBWithDSN(t *testing.T) {
	valid := "postgres://reader:synthetic@db.example.test/board"
	ctx := context.Background()
	for name, tc := range map[string]struct {
		cfg     config.Config
		wantNil bool
		wantErr bool
	}{
		"http rollback ignores invalid DSN": {
			cfg: config.Config{Profile: "retro", AutoTraderReads: "http",
				BoardData: config.BoardData{PostgresDSN: "invalid://reader:synthetic@db.example.test/board"}},
			wantNil: true,
		},
		"db without DSN falls back": {
			cfg:     config.Config{Profile: "retro", AutoTraderReads: "db"},
			wantNil: true,
		},
		"board profile untouched": {
			cfg:     config.Config{Profile: config.BoardProfile, AutoTraderReads: "db", BoardData: config.BoardData{PostgresDSN: valid}},
			wantNil: true,
		},
		"retro db with DSN opens shared pool": {
			cfg: config.Config{Profile: "retro", AutoTraderReads: "db", BoardData: config.BoardData{PostgresDSN: valid}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			db, err := openRetroMockPostgres(ctx, tc.cfg)
			if (err != nil) != tc.wantErr {
				t.Fatalf("openRetroMockPostgres err = %v, wantErr=%v", err, tc.wantErr)
			}
			if (db == nil) != tc.wantNil {
				t.Fatalf("openRetroMockPostgres db = %v, wantNil=%v", db, tc.wantNil)
			}
			if db != nil {
				db.Close()
			}
		})
	}
}

// A retro db-mode process must not run the board's barlab startup check: its
// runtime login owns only the mock review tables, and the retro pool must not
// be passed through the board PostgreSQL parameter. The board pool points at
// a refused port so a barlab.Check call would fail immediately.
func TestRetroDBModeSkipsBoardBarlabCheck(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	boardPool, err := boarddata.OpenPostgres(ctx, "postgres://reader:synthetic@127.0.0.1:1/board")
	if err != nil {
		t.Fatal(err)
	}
	defer boardPool.Close()
	useStoredChart(t, &fakeStoredChart{})
	cfg := config.Config{
		Profile:         "retro",
		AutoTraderReads: "db",
		BoardData:       config.BoardData{PostgresDSN: "postgres://reader:synthetic@db.example.test/board"},
		StoredChartDSN:  "postgres://reader:synthetic@db.example.test/chart",
	}
	h, err := newHandler(ctx, cfg, slog.New(slog.DiscardHandler),
		observe.NewMetrics(), nil, nil, boardPool, &boarddata.Postgres{})
	if err != nil || h == nil {
		t.Fatalf("retro db-mode handler = %v, %v; want handler without barlab check", h, err)
	}

	// Db mode without a board DSN still reaches the HTTP mock fallback because
	// retro never enters the board barlab block.
	cfgNoDSN := config.Config{Profile: "retro", AutoTraderReads: "db",
		StoredChartDSN: "postgres://reader:synthetic@db.example.test/chart"}
	h, err = newHandler(ctx, cfgNoDSN, slog.New(slog.DiscardHandler),
		observe.NewMetrics(), nil, nil, nil, nil)
	if err != nil || h == nil {
		t.Fatalf("retro db-mode without board DSN = %v, %v; want HTTP fallback handler", h, err)
	}
}

func TestRetroHealthUsesStaticHealth(t *testing.T) {
	failing := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	cfg := config.Config{Profile: "retro"}
	h, err := newHandler(context.Background(), cfg, slog.New(slog.DiscardHandler),
		observe.NewMetrics(), nil, failing, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("retro /healthz status = %d, want the base static 200", rec.Code)
	}
}

// criterion_results and the board page take their mock source from the same
// selection as the two mock tools, in both profiles; otherwise the AT upstream
// is passed through as it is, nil included.
func TestCriterionMockFollowsTheMockToolSelection(t *testing.T) {
	db := &boarddata.Postgres{}
	upstream := &autotrader.Provider{}
	for _, profile := range []string{"retro", config.BoardProfile} {
		for name, tc := range map[string]struct {
			reads    string
			db       *boarddata.Postgres
			upstream criterionresults.MockSource
			want     criterionresults.MockSource
		}{
			"db":                       {"db", db, upstream, db},
			"db without upstream":      {"db", db, nil, db},
			"db without pool":          {"db", nil, upstream, upstream},
			"http":                     {"http", db, upstream, upstream},
			"unresolved switch":        {"", db, upstream, upstream},
			"http without an upstream": {"http", db, nil, nil},
		} {
			got := criterionMock(config.Config{Profile: profile, AutoTraderReads: tc.reads}, tc.db, tc.upstream)
			if got != tc.want {
				t.Errorf("%s %s: criterionMock = %T, want %T", profile, name, got, tc.want)
			}
		}
	}
}
