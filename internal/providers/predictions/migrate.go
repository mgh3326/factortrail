package predictions

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"time"
)

//go:embed migrations/*.sql migrations/down/*.sql
var migrationFiles embed.FS

// migrationLockKey is the advisory-lock key that serialises concurrent
// migrate runs. It is transaction-scoped, so it never outlives a run.
const migrationLockKey int64 = 0x6674_6d69_6772 // "ftmigr"

var migrationNameRE = regexp.MustCompile(`^[0-9]{4}_[a-z0-9_]+\.sql$`)

// Migration is one embedded SQL file.
type Migration struct {
	Version string // the file name without ".sql", for example 0001_chart_predictions
	SQL     string
}

// Migrations returns the embedded migrations in apply order.
func Migrations() ([]Migration, error) {
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		return nil, err
	}
	var out []Migration
	for _, e := range entries {
		if e.IsDir() && e.Name() == "down" {
			continue
		}
		if !migrationNameRE.MatchString(e.Name()) {
			return nil, fmt.Errorf("migration file %q does not match NNNN_name.sql", e.Name())
		}
		body, err := migrationFiles.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, Migration{Version: strings.TrimSuffix(e.Name(), ".sql"), SQL: string(body)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

const ensureMigrationsTable = `CREATE TABLE IF NOT EXISTS factortrail.schema_migrations (
	version    text PRIMARY KEY,
	applied_at timestamptz NOT NULL DEFAULT clock_timestamp()
)`

// Migrate applies every pending migration, each in its own transaction, and
// records it in factortrail.schema_migrations. It returns the versions it
// applied; a rerun with nothing pending returns none. The schema must exist
// already: Migrate never creates a schema or a role.
func (s *Store) Migrate(ctx context.Context) ([]string, error) {
	all, err := Migrations()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var applied []string
	for _, m := range all {
		done, err := s.applyOne(ctx, m)
		if err != nil {
			return applied, fmt.Errorf("migration %s: %w", m.Version, err)
		}
		if done {
			applied = append(applied, m.Version)
		}
	}
	return applied, nil
}

func (s *Store) applyOne(ctx context.Context, m Migration) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", migrationLockKey); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, ensureMigrationsTable); err != nil {
		return false, fmt.Errorf("factortrail.schema_migrations is not writable (the schema must exist and this role must own it): %w", err)
	}
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM factortrail.schema_migrations WHERE version = $1)", m.Version).Scan(&exists); err != nil {
		return false, err
	}
	if exists {
		return false, nil
	}
	if _, err := tx.Exec(ctx, m.SQL); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO factortrail.schema_migrations (version) VALUES ($1)", m.Version); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// MigrateDown rolls back the named migration only if it is the latest applied
// version and ships with a down script. The script and ledger change are atomic.
func (s *Store) MigrateDown(ctx context.Context, version string) error {
	if !migrationNameRE.MatchString(version + ".sql") {
		return fmt.Errorf("invalid migration version %q", version)
	}
	body, err := migrationFiles.ReadFile("migrations/down/" + version + ".sql")
	if err != nil {
		return fmt.Errorf("migration %q has no down script", version)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", migrationLockKey); err != nil {
		return err
	}
	var latest string
	if err := tx.QueryRow(ctx, "SELECT COALESCE(MAX(version), '') FROM factortrail.schema_migrations").Scan(&latest); err != nil {
		return err
	}
	if latest != version {
		return fmt.Errorf("migration %q is not the latest applied migration", version)
	}
	if _, err := tx.Exec(ctx, string(body)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM factortrail.schema_migrations WHERE version = $1", version); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
