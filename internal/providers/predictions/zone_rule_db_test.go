package predictions

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/zonerecord"
	"github.com/mgh3326/factortrail/internal/zonerecord/zonetest"
)

const zoneRuleMigration = "0039_zone_rule_records"

var zoneTables = []string{"zone_rule_scans", "zone_rule_candidates", "zone_rule_outcomes"}

// zoneHour counts from the first hour boundary after the rule's bound.
func zoneHour(hours int) time.Time {
	return time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC).Add(time.Duration(hours) * time.Hour)
}

func zoneExchange() *zonetest.Exchange {
	ex := zonetest.NewExchange()
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	ex.Walk("BTCUSDT", start, zoneHour(120), 11)
	ex.Walk("ETHUSDT", start, zoneHour(120), 12)
	// A minute that never arrives gives gap_minutes outcomes.
	ex.Hide("BTCUSDT", "1m", zoneHour(31).Add(7*time.Minute))
	return ex
}

func zoneRunner(ex *zonetest.Exchange, store zonerecord.Store, symbols ...string) zonerecord.Runner {
	return zonerecord.Runner{Klines: binancepublic.NewWithTransport(ex), Store: store, Symbols: symbols}
}

func zoneRun(t *testing.T, r zonerecord.Runner, ex *zonetest.Exchange, hour time.Time) zonerecord.Report {
	t.Helper()
	now := hour.Add(5 * time.Minute)
	ex.Now = now
	report := r.Run(context.Background(), now, false)
	for _, s := range report.Symbols {
		if s.Error != "" {
			t.Fatalf("%s: %s %v", s.Symbol, s.Error, s.Cause())
		}
	}
	return report
}

func zoneCounts(t *testing.T, s *Store) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, table := range zoneTables {
		var n int
		if err := s.pool.QueryRow(context.Background(), "SELECT count(*) FROM factortrail."+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		out[table] = n
	}
	return out
}

// zoneList reads every record in pages of limit and checks the paging order.
func zoneList(t *testing.T, s *Store, limit int) []zonerecord.Record {
	t.Helper()
	var out []zonerecord.Record
	var cursor *zonerecord.Cursor
	for {
		page, next, err := s.ListZoneRecords(context.Background(), zonerecord.Rule, cursor, limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) > limit || next != nil && len(page) != limit {
			t.Fatalf("page of %d with next %v", len(page), next)
		}
		out = append(out, page...)
		if next == nil {
			break
		}
		cursor = next
	}
	for i := 1; i < len(out); i++ {
		a, b := out[i-1], out[i]
		if b.FormedOpen.After(a.FormedOpen) || b.FormedOpen.Equal(a.FormedOpen) && b.Symbol <= a.Symbol {
			t.Fatalf("not newest first without repeats: %s %s before %s %s", a.Symbol, a.FormedOpen, b.Symbol, b.FormedOpen)
		}
	}
	return out
}

// The same runs give the same records from the tables as from memory, a second
// run at one as-of adds nothing, and the reads page them.
func TestZoneRuleDBRecordsAndReads(t *testing.T) {
	owner, _ := migratedThrough(t, zoneRuleMigration)
	memory := zonetest.NewStore()
	ex := zoneExchange()
	for _, hour := range []int{3, 20, 21, 40, 41, 60, 61, 100} {
		zoneRun(t, zoneRunner(ex, owner, "BTCUSDT", "ETHUSDT"), ex, zoneHour(hour))
		zoneRun(t, zoneRunner(ex, memory, "BTCUSDT", "ETHUSDT"), ex, zoneHour(hour))
	}
	want := zonetest.Comparable(memory.Records())
	all := zoneList(t, owner, 3)
	states := map[string]int{}
	for _, r := range all {
		if r.Outcome == nil {
			states["none"]++
			continue
		}
		states[r.Outcome.State]++
		if r.Outcome.RecordedAt.IsZero() {
			t.Error("recorded_at is not read")
		}
	}
	if states["closed"] == 0 || states["gap_minutes"] == 0 || states["none"] == 0 {
		t.Fatalf("too little variety: %v", states)
	}
	zonetest.Sort(all)
	if got := zonetest.Comparable(all); !reflect.DeepEqual(got, want) {
		if len(got) != len(want) {
			t.Fatalf("%d records, memory has %d", len(got), len(want))
		}
		for i := range want {
			if !reflect.DeepEqual(got[i], want[i]) {
				t.Fatalf("record %d:\n got %+v %+v\nwant %+v %+v", i, got[i].Candidate, got[i].Outcome, want[i].Candidate, want[i].Outcome)
			}
		}
	}

	before := zoneCounts(t, owner)
	zoneRun(t, zoneRunner(ex, owner, "BTCUSDT", "ETHUSDT"), ex, zoneHour(100))
	if after := zoneCounts(t, owner); !reflect.DeepEqual(after, before) {
		t.Fatalf("second run at the same as-of wrote rows: %v, then %v", before, after)
	}

	scans, err := owner.LastZoneScans(context.Background(), zonerecord.Rule)
	if err != nil || len(scans) != 2 || !scans["BTCUSDT"].Equal(zoneHour(100)) || !scans["ETHUSDT"].Equal(zoneHour(100)) {
		t.Fatalf("last scans %v, %v", scans, err)
	}
	if page, next, err := owner.ListZoneRecords(context.Background(), "another-rule", nil, 0); err != nil || len(page) != 0 || next != nil {
		t.Fatalf("another rule: %v %v %v", page, next, err)
	}
	for _, limit := range []int{-1, ZoneRecordsMaxLimit + 1} {
		if _, _, err := owner.ListZoneRecords(context.Background(), zonerecord.Rule, nil, limit); !errors.Is(err, ErrInvalid) {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
}

// The board's two reads give back what was written, and a rule over the bound
// is an error rather than a partial list.
func TestZoneRuleDBPageReads(t *testing.T) {
	owner, _ := migratedThrough(t, zoneRuleMigration)
	ctx := context.Background()
	memory := zonetest.NewStore()
	ex := zoneExchange()
	for _, hour := range []int{20, 40, 60} {
		zoneRun(t, zoneRunner(ex, owner, "BTCUSDT", "ETHUSDT"), ex, zoneHour(hour))
		zoneRun(t, zoneRunner(ex, memory, "BTCUSDT", "ETHUSDT"), ex, zoneHour(hour))
	}
	all, err := owner.ZoneRecords(ctx, zonerecord.Rule)
	if err != nil || len(all) < 2 {
		t.Fatalf("%d records, %v", len(all), err)
	}
	scans, err := owner.LastZoneScans(ctx, zonerecord.Rule)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, snapshotScans, err := owner.ReadZoneRecordList(ctx, zonerecord.Rule)
	if err != nil || !reflect.DeepEqual(snapshot, all) || !reflect.DeepEqual(snapshotScans, scans) {
		t.Fatalf("snapshot read: %d records, scans %v, %v", len(snapshot), snapshotScans, err)
	}
	if _, _, err := owner.ReadZoneRecordList(ctx, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty rule: %v", err)
	}
	if paged := zoneList(t, owner, 3); !reflect.DeepEqual(all, paged) {
		t.Fatalf("the whole read differs from the pages: %d and %d records", len(all), len(paged))
	}
	for _, want := range all {
		got, found, err := owner.ZoneRecord(ctx, zonerecord.Rule, want.Symbol, want.FormedOpen)
		if err != nil || !found || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s %s: %v %v %+v", want.Symbol, want.FormedOpen, found, err, got)
		}
	}
	zonetest.Sort(all)
	if !reflect.DeepEqual(zonetest.Comparable(all), zonetest.Comparable(memory.Records())) {
		t.Fatal("the read records differ from the written ones")
	}

	if got, err := owner.zoneRecordsWithin(ctx, zonerecord.Rule, len(all)); err != nil || len(got) != len(all) {
		t.Fatalf("at the bound: %d records, %v", len(got), err)
	}
	if got, err := owner.zoneRecordsWithin(ctx, zonerecord.Rule, len(all)-1); !errors.Is(err, errZoneRecordsBound) || got != nil {
		t.Fatalf("over the bound: %d records, %v", len(got), err)
	}
	for name, at := range map[string]time.Time{"another hour": zoneHour(5000), "another rule": all[0].FormedOpen} {
		rule := zonerecord.Rule
		if name == "another rule" {
			rule = "another-rule"
		}
		if _, found, err := owner.ZoneRecord(ctx, rule, all[0].Symbol, at); err != nil || found {
			t.Errorf("%s: %v %v", name, found, err)
		}
	}
}

// zoneRoleStore is a store whose connections act as a new non-owner role with
// schema USAGE and the given table privileges, and no sequence privilege.
func zoneRoleStore(t *testing.T, owner *Store, suffix, privileges string) *Store {
	t.Helper()
	ctx := context.Background()
	role := pgx.Identifier{owner.pool.Config().ConnConfig.Database + suffix}.Sanitize()
	if _, err := owner.pool.Exec(ctx, "CREATE ROLE "+role); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, statement := range []string{"DROP OWNED BY ", "DROP ROLE "} {
			if _, err := owner.pool.Exec(ctx, statement+role); err != nil {
				t.Error(err)
			}
		}
	})
	grants := []string{"GRANT USAGE ON SCHEMA factortrail TO " + role}
	for _, table := range zoneTables {
		grants = append(grants, "GRANT "+privileges+" ON factortrail."+table+" TO "+role)
	}
	for _, grant := range grants {
		if _, err := owner.pool.Exec(ctx, grant); err != nil {
			t.Fatal(err)
		}
	}
	cfg := owner.pool.Config()
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+role)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &Store{pool: pool}
}

// The serve role records with SELECT and INSERT alone. A dry run needs SELECT
// only: it takes no write path.
func TestZoneRuleDBServeRoleAndDryRun(t *testing.T) {
	owner, _ := migratedThrough(t, zoneRuleMigration)
	reader := zoneRoleStore(t, owner, "_zone_read", "SELECT")
	serve := zoneRoleStore(t, owner, "_zone_serve", "SELECT, INSERT")
	ex := zoneExchange()
	now := zoneHour(40).Add(5 * time.Minute)
	ex.Now = now

	dry := zoneRunner(ex, reader, "BTCUSDT").Run(context.Background(), now, true)
	if dry.Failed() || dry.Symbols[0].NewCandidates == 0 {
		t.Fatalf("dry run: %+v %v", dry.Symbols, dry.Symbols[0].Cause())
	}
	denied := zoneRunner(ex, reader, "BTCUSDT").Run(context.Background(), now, false)
	if !denied.Failed() || denied.Symbols[0].Error != "database" {
		t.Fatalf("a reader recorded: %+v", denied.Symbols)
	}
	if counts := zoneCounts(t, owner); counts["zone_rule_scans"]+counts["zone_rule_candidates"]+counts["zone_rule_outcomes"] != 0 {
		t.Fatalf("rows after dry and refused runs: %v", counts)
	}

	report := zoneRun(t, zoneRunner(ex, serve, "BTCUSDT"), ex, zoneHour(40))
	if !reflect.DeepEqual(report.Symbols, dry.Symbols) {
		t.Errorf("serve %+v\ndry %+v", report.Symbols, dry.Symbols)
	}
	if got := zoneList(t, serve, 50); len(got) != report.Symbols[0].NewCandidates {
		t.Errorf("%d records, %d new candidates", len(got), report.Symbols[0].NewCandidates)
	}
}

// pausedKlines stops at its first read until released.
type pausedKlines struct {
	zonerecord.Klines
	once             sync.Once
	entered, release chan struct{}
}

func (p *pausedKlines) ClosedRange(ctx context.Context, symbol, tf string, from, until time.Time) ([]binancepublic.Kline, error) {
	p.once.Do(func() {
		close(p.entered)
		<-p.release
	})
	return p.Klines.ClosedRange(ctx, symbol, tf, from, until)
}

// The lock transaction ends by itself after 30 minutes, and the plan step runs
// under a shorter deadline so the program stops before the server.
func TestZoneRuleDBRecordZonesIdleAndPlanDeadline(t *testing.T) {
	owner, _ := migratedThrough(t, zoneRuleMigration)
	ctx := context.Background()

	var setting int64
	var remaining time.Duration
	err := owner.RecordZones(ctx, "zone-deadline-rule", "BTCUSDT", func(planCtx context.Context, state zonerecord.SymbolState) (zonerecord.Batch, error) {
		deadline, ok := planCtx.Deadline()
		if !ok {
			return zonerecord.Batch{}, errors.New("the plan context has no deadline")
		}
		remaining = time.Until(deadline)
		tx, ok := planCtx.Value(zonePlanTxKey{}).(pgx.Tx)
		if !ok {
			return zonerecord.Batch{}, errors.New("the plan context has no transaction")
		}
		if err := tx.QueryRow(planCtx, `SELECT extract(epoch FROM current_setting('idle_in_transaction_session_timeout')::interval)::bigint`).Scan(&setting); err != nil {
			return zonerecord.Batch{}, err
		}
		return zonerecord.Batch{HoursThrough: zoneHour(0)}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if setting != 30*60 {
		t.Errorf("idle_in_transaction_session_timeout = %d seconds, want %d", setting, 30*60)
	}
	if remaining <= 0 || remaining > zonePlanTimeout {
		t.Errorf("the plan deadline is in %v, want at most %v", remaining, zonePlanTimeout)
	}

	// Reaching the plan deadline ends that run with an error, not a skipped lock.
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	entered := false
	err = owner.RecordZones(short, "zone-deadline-rule", "ETHUSDT", func(planCtx context.Context, state zonerecord.SymbolState) (zonerecord.Batch, error) {
		entered = true
		<-planCtx.Done()
		return zonerecord.Batch{}, planCtx.Err()
	})
	if !entered {
		t.Fatalf("the plan did not start before the deadline: %v", err)
	}
	if err == nil || errors.Is(err, zonerecord.ErrLocked) {
		t.Fatalf("reaching the plan deadline returned %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the plan deadline returned %v", err)
	}
}

// Two processes at once store each row once: the second is turned away while
// the first holds the lock, and adds nothing after it.
func TestZoneRuleDBTwoProcesses(t *testing.T) {
	owner, _ := migratedThrough(t, zoneRuleMigration)
	ctx := context.Background()
	other, err := Open(ctx, owner.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	ex := zoneExchange()
	now := zoneHour(40).Add(5 * time.Minute)
	ex.Now = now
	reference := zonetest.NewStore()
	zoneRun(t, zoneRunner(ex, reference, "BTCUSDT"), ex, zoneHour(40))
	records := len(reference.Records())

	first := zoneRunner(ex, owner, "BTCUSDT")
	paused := &pausedKlines{Klines: first.Klines, entered: make(chan struct{}), release: make(chan struct{})}
	first.Klines = paused
	done := make(chan zonerecord.Report, 1)
	go func() { done <- first.Run(ctx, now, false) }()
	select {
	case <-paused.entered:
	case report := <-done:
		t.Fatalf("the first run ended early: %+v", report.Symbols)
	}
	second := zoneRunner(ex, other, "BTCUSDT").Run(ctx, now, false)
	close(paused.release)
	got := <-done
	if second.Failed() || second.Symbols[0].Skipped != "locked" || got.Failed() || got.Symbols[0].NewCandidates != records {
		t.Fatalf("first %+v, second %+v", got.Symbols, second.Symbols)
	}
	want := zoneCounts(t, owner)
	if want["zone_rule_candidates"] != records || want["zone_rule_scans"] != 1 {
		t.Fatalf("rows %v, want %d candidates", want, records)
	}

	// Both at once, without the pause.
	var wg sync.WaitGroup
	for _, store := range []*Store{owner, other} {
		wg.Go(func() {
			if report := zoneRunner(ex, store, "BTCUSDT").Run(ctx, now, false); report.Failed() {
				t.Errorf("concurrent run: %+v", report.Symbols)
			}
		})
	}
	wg.Wait()
	if after := zoneCounts(t, owner); !reflect.DeepEqual(after, want) {
		t.Fatalf("rows %v, want %v", after, want)
	}
}

// Acceptance 8: nothing edits, deletes or truncates the records.
func TestZoneRuleDBIsAppendOnly(t *testing.T) {
	s, _ := migratedThrough(t, zoneRuleMigration)
	ctx := context.Background()
	refused := func(when string) {
		t.Helper()
		for _, table := range zoneTables {
			for _, query := range []string{
				"UPDATE factortrail." + table + " SET rule = rule",
				"DELETE FROM factortrail." + table,
				"TRUNCATE factortrail." + table + " CASCADE",
				"BEGIN; SET LOCAL session_replication_role = replica; DELETE FROM factortrail." + table + "; COMMIT",
			} {
				conn, err := s.pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				_, err = conn.Exec(ctx, query)
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
					t.Errorf("%s: %s: %v", when, query, err)
				}
				_, _ = conn.Exec(ctx, "ROLLBACK")
				conn.Release()
			}
		}
	}
	refused("empty")
	ex := zoneExchange()
	zoneRun(t, zoneRunner(ex, s, "BTCUSDT"), ex, zoneHour(40))
	before := zoneCounts(t, s)
	for table, n := range before {
		if n == 0 {
			t.Fatalf("no row in %s", table)
		}
	}
	refused("with rows")
	if after := zoneCounts(t, s); !reflect.DeepEqual(after, before) {
		t.Fatalf("rows changed: %v, then %v", before, after)
	}
}

// Acceptance 8: the unique keys and CHECKs hold.
func TestZoneRuleDBConstraints(t *testing.T) {
	s, _ := migratedThrough(t, zoneRuleMigration)
	ctx := context.Background()
	refused := func(name, code, constraint, query string, args ...any) {
		t.Helper()
		_, err := s.pool.Exec(ctx, query, args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != code || constraint != "" && pgErr.ConstraintName != constraint {
			t.Errorf("%s: %v, want %s %s", name, err, code, constraint)
		}
	}
	accepted := func(query string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	at := zoneHour(0)

	const scan = `INSERT INTO factortrail.zone_rule_scans (rule, symbol, hours_through) VALUES ('r', 'BTCUSDT', $1)`
	accepted(scan, at)
	refused("scan twice", "23505", "zone_rule_scans_pkey", scan, at)

	const candidate = `INSERT INTO factortrail.zone_rule_candidates
		(rule, symbol, formed_open, confirmed_at, top, mid, bottom, stop, average, risk, stop_percent, first_seen_at, backfilled)
		VALUES ('r', 'BTCUSDT', $1, $2, 105, 103, 101, $3::text::numeric, 102.5, $4::text::numeric, 2, $5, $6)`
	confirmed := at.Add(time.Hour)
	refused("late confirmation", "23514", "zone_rule_candidates_confirmed", candidate, at, confirmed.Add(time.Hour), "100.45", "2.05", confirmed, false)
	refused("stop above the zone", "23514", "zone_rule_candidates_prices", candidate, at, confirmed, "102", "0.5", confirmed, false)
	refused("wrong risk", "23514", "zone_rule_candidates_prices", candidate, at, confirmed, "100.45", "2", confirmed, false)
	refused("backfill not marked", "23514", "zone_rule_candidates_backfilled", candidate, at, confirmed, "100.45", "2.05", confirmed.Add(3*time.Hour), false)
	refused("backfill marked early", "23514", "zone_rule_candidates_backfilled", candidate, at, confirmed, "100.45", "2.05", confirmed.Add(2*time.Hour), true)
	accepted(candidate, at, confirmed, "100.45", "2.05", confirmed.Add(2*time.Hour), false)
	refused("candidate twice", "23505", "zone_rule_candidates_pkey", candidate, at, confirmed, "100.45", "2.05", confirmed, false)

	type row struct {
		state, exit, reason, gross, net, executions any
		eligible                                    bool
		formed                                      time.Time
	}
	good := row{"closed", "stopped", "", "-1", "-1.1", `[{"kind":"fill"}]`, true, at}
	const outcome = `INSERT INTO factortrail.zone_rule_outcomes
		(rule, symbol, formed_open, state, exit, t1, reward, eligible, reason, gross_r, net_r, executions, resolved_as_of)
		VALUES ('r', 'BTCUSDT', $1, $2, $3, 106.6, 2, $4, $5, $6::text::numeric, $7::text::numeric, $8::text::jsonb, now())`
	args := func(r row) []any {
		return []any{r.formed, r.state, r.exit, r.eligible, r.reason, r.gross, r.net, r.executions}
	}
	for _, c := range []struct {
		name, code, constraint string
		change                 func(*row)
	}{
		{"open state", "23514", "", func(r *row) { r.state, r.exit = "open", nil }},
		{"unknown exit", "23514", "zone_rule_outcomes_exit_check", func(r *row) { r.exit = "sold" }},
		{"closed without exit", "23514", "zone_rule_outcomes_exit", func(r *row) { r.exit = nil }},
		{"unfilled with exit", "23514", "zone_rule_outcomes_exit", func(r *row) { r.state, r.gross, r.net, r.executions = "unfilled", "0", "0", `[]` }},
		{"closed without R", "23514", "zone_rule_outcomes_r", func(r *row) { r.gross, r.net = nil, nil }},
		{"half an R", "23514", "zone_rule_outcomes_r", func(r *row) { r.net = nil }},
		{"gap with R", "23514", "zone_rule_outcomes_r", func(r *row) { r.state, r.exit = "gap_minutes", nil }},
		{"closed without executions", "23514", "zone_rule_outcomes_closed", func(r *row) { r.executions = `[]` }},
		{"unfilled with executions", "23514", "zone_rule_outcomes_unfilled", func(r *row) { r.state, r.exit, r.gross, r.net = "unfilled", nil, "0", "0" }},
		{"unfilled with a result", "23514", "zone_rule_outcomes_unfilled", func(r *row) { r.state, r.exit, r.executions = "unfilled", nil, `[]` }},
		{"eligible with a reason", "23514", "zone_rule_outcomes_eligible", func(r *row) { r.reason = "stop_too_small" }},
		{"ineligible without a reason", "23514", "zone_rule_outcomes_eligible", func(r *row) { r.eligible = false }},
		{"unknown reason", "23514", "zone_rule_outcomes_reason_check", func(r *row) { r.eligible, r.reason = false, "other" }},
		{"executions not a list", "23514", "", func(r *row) { r.executions = `{}` }},
		{"no candidate", "23503", "", func(r *row) { r.formed = at.Add(time.Hour) }},
	} {
		changed := good
		c.change(&changed)
		refused(c.name, c.code, c.constraint, outcome, args(changed)...)
	}
	accepted(outcome, args(good)...)
	refused("outcome twice", "23505", "zone_rule_outcomes_pkey", outcome, args(good)...)
}

func TestZoneRuleDBDownRefusesWithRows(t *testing.T) {
	ctx := context.Background()
	confirmed := zoneHour(1)
	for name, insert := range map[string]string{
		"a scan": `INSERT INTO factortrail.zone_rule_scans (rule, symbol, hours_through) VALUES ('r', 'BTCUSDT', $1)`,
		"a candidate": `INSERT INTO factortrail.zone_rule_candidates
			(rule, symbol, formed_open, confirmed_at, top, mid, bottom, stop, average, risk, stop_percent, first_seen_at, backfilled)
			VALUES ('r', 'BTCUSDT', $1::timestamptz - interval '1 hour', $1, 105, 103, 101, 100.45, 102.5, 2.05, 2, $1, false)`,
	} {
		s, _ := migratedThrough(t, zoneRuleMigration)
		if _, err := s.pool.Exec(ctx, insert, confirmed); err != nil {
			t.Fatal(err)
		}
		var pgErr *pgconn.PgError
		if err := s.MigrateDown(ctx, zoneRuleMigration); !errors.As(err, &pgErr) || pgErr.Code != "23001" {
			t.Errorf("down with %s: %v", name, err)
		}
	}
	empty, _ := migratedThrough(t, zoneRuleMigration)
	if err := empty.MigrateDown(ctx, zoneRuleMigration); err != nil {
		t.Fatal(err)
	}
	applied, err := empty.Migrate(ctx)
	if err != nil || len(applied) == 0 || applied[0] != zoneRuleMigration {
		t.Fatalf("applied again %v, %v", applied, err)
	}
}
