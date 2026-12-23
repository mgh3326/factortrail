package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/zonerecord"
)

const zoneRecordUsage = `usage: factortrail zone-record [--dry-run]

Looks at the closed hours of each symbol, stores the zones the rule finds and
the outcomes that became final, and prints one JSON line. --dry-run reads and
computes but writes nothing. It reads ` + config.EnvPredictionsPostgresDSN + ` (never a
flag) and runs as the serve role. See docs/zone-record.md.

Exit 0: every symbol done. Exit 1: a symbol or the database failed. Exit 2: bad
usage or setting.
`

// zonePause is the wait between two exchange requests.
const zonePause = 250 * time.Millisecond

type zoneStore interface {
	zonerecord.Store
	Close()
}

// The store, the exchange reader and the clock. Tests replace them.
var (
	openZoneStore = func(ctx context.Context, dsn string) (zoneStore, error) { return predictions.Open(ctx, dsn) }
	newZoneRunner = func(store zonerecord.Store) zonerecord.Runner {
		return zonerecord.Runner{Klines: binancepublic.New(), Store: store, Pause: zonePause}
	}
	zoneNow = time.Now
)

// zoneRecord is the zone-record subcommand. Exit codes follow run: 0 done, 1 a
// symbol or database failure, 2 a refused invocation or setting.
func zoneRecord(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(stdout, zoneRecordUsage)
		return 0
	}
	dryRun := len(args) == 1 && args[0] == "--dry-run"
	if len(args) != 0 && !dryRun {
		fmt.Fprint(stderr, zoneRecordUsage)
		return 2
	}
	dsn := strings.TrimSpace(getenv(config.EnvPredictionsPostgresDSN))
	if dsn == "" {
		fmt.Fprintf(stderr, "factortrail: %s is not set\n", config.EnvPredictionsPostgresDSN)
		return 2
	}
	store, err := openZoneStore(ctx, dsn)
	if err != nil {
		fmt.Fprintf(stderr, "factortrail: %s\n", redact(err.Error(), dsn))
		return 2
	}
	defer store.Close()
	report := newZoneRunner(store).Run(ctx, zoneNow(), dryRun)
	line, err := json.Marshal(report)
	if err != nil {
		fmt.Fprintln(stderr, "factortrail: zone-record: the report could not be encoded")
		return 1
	}
	fmt.Fprintf(stdout, "%s\n", line)
	for _, s := range report.Symbols {
		if s.Error != "" {
			fmt.Fprintf(stderr, "factortrail: zone-record: %s: %s: %s\n", s.Symbol, s.Error, redact(s.Cause().Error(), dsn))
		}
	}
	if report.Failed() {
		return 1
	}
	return 0
}
