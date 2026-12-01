package boarddata

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestPostgresPoolSettings(t *testing.T) {
	cfg, err := postgresConfig("postgres://reader:synthetic@db.example.test/board?sslmode=require")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxConns != 4 || cfg.MinConns != 0 || cfg.MinIdleConns != 0 {
		t.Fatal("pool must be bounded and open connections on demand")
	}
	conn := cfg.ConnConfig
	if conn.ConnectTimeout != operationTimeout || conn.DefaultQueryExecMode != pgx.QueryExecModeExec {
		t.Fatal("unexpected PostgreSQL execution settings")
	}
	for key, want := range map[string]string{
		"default_transaction_read_only": "on",
		"statement_timeout":             "1500",
		"search_path":                   "pg_catalog",
	} {
		if conn.RuntimeParams[key] != want {
			t.Errorf("unexpected PostgreSQL startup parameter %s", key)
		}
	}
}

func TestPostgresRejectsStartupOptionOverride(t *testing.T) {
	_, err := postgresConfig("postgres://reader:synthetic@db.example.test/board?options=-c+default_transaction_read_only%3Doff")
	if err == nil {
		t.Fatal("accepted a startup option override")
	}
}
