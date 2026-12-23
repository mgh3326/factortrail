package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/zonerecord"
	"github.com/mgh3326/factortrail/internal/zonerecord/zonetest"
)

const zoneDSN = "postgres://ft_serve:zone-secret@db.invalid:5432/factortrail"

var zoneNowForTest = time.Date(2026, 12, 25, 6, 5, 0, 0, time.UTC)

// fakeZoneRecord points the command at a made-up exchange, a store in memory
// and a fixed clock.
func fakeZoneRecord(t *testing.T, store zoneStore, openErr error) *zonetest.Exchange {
	t.Helper()
	ex := zonetest.NewExchange()
	start := zoneNowForTest.Add(-5 * 24 * time.Hour).Truncate(time.Hour)
	for _, symbol := range zonerecord.Symbols() {
		ex.Flat(symbol, start, zoneNowForTest.Truncate(time.Hour), "101")
	}
	b1 := zoneNowForTest.Truncate(time.Hour).Add(-6 * time.Hour)
	ex.Hour("BTCUSDT", b1, "101", "101", "100.45", "101")
	ex.Hour("BTCUSDT", b1.Add(time.Hour), "101", "106", "101", "105")
	ex.Hour("BTCUSDT", b1.Add(2*time.Hour), "105", "106.6", "105", "106")
	// The hour after the confirmation falls through every rung and the stop.
	ex.Hour("BTCUSDT", b1.Add(3*time.Hour), "101", "101", "100", "101")

	open, runner, now := openZoneStore, newZoneRunner, zoneNow
	t.Cleanup(func() { openZoneStore, newZoneRunner, zoneNow = open, runner, now })
	openZoneStore = func(context.Context, string) (zoneStore, error) { return store, openErr }
	newZoneRunner = func(s zonerecord.Store) zonerecord.Runner {
		return zonerecord.Runner{Klines: binancepublic.NewWithTransport(ex), Store: s}
	}
	zoneNow = func() time.Time { return zoneNowForTest }
	return ex
}

func runZoneRecord(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	env := envMap(config.EnvPredictionsPostgresDSN + "=" + zoneDSN)
	code = run(context.Background(), append([]string{"zone-record"}, args...), env, &out, &errb, nil)
	if strings.Contains(out.String()+errb.String(), "zone-secret") {
		t.Fatalf("output holds the DSN:\n%s\n%s", out.String(), errb.String())
	}
	return code, out.String(), errb.String()
}

func zoneReport(t *testing.T, stdout string) zonerecord.Report {
	t.Helper()
	if strings.Count(stdout, "\n") != 1 {
		t.Fatalf("want one line, got %q", stdout)
	}
	var report zonerecord.Report
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("%q: %v", stdout, err)
	}
	return report
}

func TestZoneRecordPrintsOneLineAndExitsZero(t *testing.T) {
	store := zonetest.NewStore()
	fakeZoneRecord(t, store, nil)
	code, stdout, stderr := runZoneRecord(t)
	if code != 0 || stderr != "" {
		t.Fatalf("code %d, stderr %q", code, stderr)
	}
	report := zoneReport(t, stdout)
	if len(report.Symbols) != 6 || report.AsOf.Format(time.RFC3339) != "2026-12-25T06:00:00Z" || report.DryRun {
		t.Fatalf("report %+v", report)
	}
	if !strings.HasPrefix(stdout, `{"rule":"zone-fvg-1h-long-v1","as_of":"2026-12-25T06:00:00Z","dry_run":false,"symbols":[{"symbol":"BTCUSDT","new_candidates":1,"new_outcomes":{"closed":1,"unfilled":0,"gap_minutes":0},"unresolved":0,"open":[]},`) {
		t.Errorf("line %s", stdout)
	}
	if len(store.Records()) != 1 || store.Rows() != 8 {
		t.Errorf("%d records, %d rows", len(store.Records()), store.Rows())
	}
}

func TestZoneRecordDryRunWritesNothing(t *testing.T) {
	store := zonetest.NewStore()
	fakeZoneRecord(t, store, nil)
	code, stdout, stderr := runZoneRecord(t, "--dry-run")
	report := zoneReport(t, stdout)
	if code != 0 || stderr != "" || !report.DryRun || report.Symbols[0].NewCandidates != 1 {
		t.Fatalf("code %d, stderr %q, %+v", code, stderr, report)
	}
	if store.WriteCalls() != 0 || store.Rows() != 0 {
		t.Fatalf("%d write calls, %d rows", store.WriteCalls(), store.Rows())
	}
}

func TestZoneRecordExitsOneWhenASymbolFails(t *testing.T) {
	store := zonetest.NewStore()
	ex := fakeZoneRecord(t, store, nil)
	ex.Status = func(r zonetest.Request) int {
		if r.Symbol == "ETHUSDT" {
			return http.StatusBadGateway
		}
		return 0
	}
	code, stdout, stderr := runZoneRecord(t)
	report := zoneReport(t, stdout)
	if code != 1 || report.Symbols[1].Error != "read" || report.Symbols[2].Error != "" {
		t.Fatalf("code %d, %+v", code, report)
	}
	if !strings.Contains(stderr, "ETHUSDT: read: ") {
		t.Errorf("stderr %q", stderr)
	}
	if !store.HoursThrough("ETHUSDT").IsZero() || store.HoursThrough("SOLUSDT").IsZero() {
		t.Error("wrong symbols wrote")
	}
}

func TestZoneRecordHidesTheDSNInErrors(t *testing.T) {
	store := zonetest.NewStore()
	store.Err = errors.New("cannot reach " + zoneDSN)
	fakeZoneRecord(t, store, nil)
	code, stdout, stderr := runZoneRecord(t)
	report := zoneReport(t, stdout)
	if code != 1 || report.Symbols[0].Error != "database" || !strings.Contains(stderr, "cannot reach [redacted]") {
		t.Fatalf("code %d, %+v, stderr %q", code, report.Symbols[0], stderr)
	}

	fakeZoneRecord(t, nil, errors.New("bad setting "+zoneDSN))
	code, stdout, stderr = runZoneRecord(t)
	if code != 2 || stdout != "" || !strings.Contains(stderr, "bad setting [redacted]") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestZoneRecordRefusesBadUsageAndSettings(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		dsn  string
	}{
		"unknown flag":   {[]string{"--since=2026-01-01"}, zoneDSN},
		"two arguments":  {[]string{"--dry-run", "--dry-run"}, zoneDSN},
		"no DSN":         {nil, ""},
		"not a URL":      {nil, "host=db password=zone-secret"},
		"DSN without db": {nil, "postgres://ft_serve:zone-secret@db.invalid"},
	} {
		var out, errb bytes.Buffer
		env := envMap(config.EnvPredictionsPostgresDSN + "=" + c.dsn)
		code := run(context.Background(), append([]string{"zone-record"}, c.args...), env, &out, &errb, nil)
		if code != 2 || out.Len() != 0 || errb.Len() == 0 {
			t.Errorf("%s: code %d, stdout %q, stderr %q", name, code, out.String(), errb.String())
		}
		if strings.Contains(errb.String(), "zone-secret") {
			t.Errorf("%s: stderr holds the password: %q", name, errb.String())
		}
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"zone-record", "-h"}, nopEnv, &out, &errb, nil); code != 0 || !strings.Contains(out.String(), "--dry-run") {
		t.Errorf("help: code %d, %q", code, out.String())
	}
}
