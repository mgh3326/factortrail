package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/boarddata"
)

func TestMockBackendForSelectsOnlyRetroDBWithPool(t *testing.T) {
	db := &boarddata.Postgres{}
	for name, tc := range map[string]struct {
		cfg  config.Config
		db   *boarddata.Postgres
		want bool
	}{
		"retro db with pool":    {config.Config{Profile: "retro", AutoTraderReads: "db"}, db, true},
		"retro http rollback":   {config.Config{Profile: "retro", AutoTraderReads: "http"}, db, false},
		"retro db without pool": {config.Config{Profile: "retro", AutoTraderReads: "db"}, nil, false},
		"board db with pool":    {config.Config{Profile: config.BoardProfile, AutoTraderReads: "db"}, db, false},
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

func TestRetroHealthUsesStaticHealth(t *testing.T) {
	failing := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	cfg := config.Config{Profile: "retro"}
	h, err := newHandler(context.Background(), cfg, slog.New(slog.DiscardHandler),
		observe.NewMetrics(), nil, failing, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("retro /healthz status = %d, want the base static 200", rec.Code)
	}
}
