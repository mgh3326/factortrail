package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

const migrateUsage = `usage: factortrail migrate [--down VERSION]

Applies the pending factortrail schema migrations, each in its own
transaction, and records them in factortrail.schema_migrations. A rerun with
nothing pending applies 0. --down reverses the latest applied version if it
ships with a down script. The schema and its owner role must already exist;
migrate creates neither, and it must run as that schema owner (serve runs as a
non-owner role). It reads ` + config.EnvPredictionsPostgresDSN + ` (never a flag).
`

// migrate is the migrate subcommand. Exit codes follow run: 0 done, 1 a
// database failure, 2 a refused invocation or setting.
func migrate(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(stdout, migrateUsage)
		return 0
	}
	down := len(args) == 2 && args[0] == "--down"
	if len(args) != 0 && !down {
		fmt.Fprint(stderr, migrateUsage)
		return 2
	}
	dsn := strings.TrimSpace(getenv(config.EnvPredictionsPostgresDSN))
	if dsn == "" {
		fmt.Fprintf(stderr, "factortrail: %s is not set\n", config.EnvPredictionsPostgresDSN)
		return 2
	}
	store, err := predictions.Open(ctx, dsn)
	if err != nil {
		fmt.Fprintf(stderr, "factortrail: %v\n", err)
		return 2
	}
	defer store.Close()
	if down {
		if err := store.MigrateDown(ctx, args[1]); err != nil {
			fmt.Fprintf(stderr, "factortrail: migrate: %s\n", redact(err.Error(), dsn))
			return 1
		}
		fmt.Fprintf(stdout, "reversed %s\n", args[1])
		return 0
	}
	applied, err := store.Migrate(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "factortrail: migrate: %s\n", redact(err.Error(), dsn))
		for _, v := range applied {
			fmt.Fprintf(stdout, "applied %s\n", v)
		}
		return 1
	}
	for _, v := range applied {
		fmt.Fprintf(stdout, "applied %s\n", v)
	}
	fmt.Fprintf(stdout, "migrations applied: %d\n", len(applied))
	return 0
}

// redact removes the DSN from a message, in case a driver error repeats it.
func redact(msg, dsn string) string {
	if dsn == "" {
		return msg
	}
	return strings.ReplaceAll(msg, dsn, "[redacted]")
}
