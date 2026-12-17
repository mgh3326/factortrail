package predictions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
)

func channelLine() Line {
	return Line{Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: KindChannel, Label: "채널",
		Anchors: []Anchor{anchorAt(0, "100.50"), anchorAt(4, "108"), anchorAt(2, "110")}}
}

func TestLineSaveListRetireRoundTrip(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	before := time.Now()
	h, err := s.InsertLine(ctx, Line{Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: KindHorizontal, Anchors: []Anchor{anchorAt(1, "150000000")}})
	if err != nil {
		t.Fatal(err)
	}
	if h.RetiredAt != nil || h.Label != nil || len(h.Anchors) != 1 || h.Anchors[0].Price != "150000000" || !h.Anchors[0].At.Equal(anchorAt(1, "").At) {
		t.Errorf("horizontal row = %+v", h)
	}
	if h.CreatedAt.Before(before.Add(-time.Minute)) || h.CreatedAt.After(time.Now().Add(time.Minute)) {
		t.Errorf("created_at %v is not the server's now", h.CreatedAt)
	}
	tr, err := s.InsertLine(ctx, validTrend())
	if err != nil {
		t.Fatal(err)
	}
	ch, err := s.InsertLine(ctx, channelLine())
	if err != nil {
		t.Fatal(err)
	}
	// Decimals come back as stored, never as floats; a reversed pair of base
	// anchors is stored in time order.
	if ch.Anchors[0].Price != "100.50" || ch.Anchors[1].Price != "108" || ch.Anchors[2].Price != "110" || ch.Label == nil || *ch.Label != "채널" {
		t.Errorf("channel row = %+v", ch)
	}
	rev := validTrend()
	rev.Anchors = []Anchor{anchorAt(4, "108"), anchorAt(0, "100")}
	if r, err := s.InsertLine(ctx, rev); err != nil || r.Anchors[0].Price != "100" {
		t.Errorf("reversed anchors: %+v, %v", r, err)
	}

	active, err := s.ListLines(ctx, LineFilter{Symbol: "UPBIT:BTCKRW", TF: "1h"})
	if err != nil || len(active) != 4 || active[0].ID <= active[1].ID {
		t.Fatalf("active list = %d rows, %v; want 4 newest first", len(active), err)
	}
	if got, _ := s.ListLines(ctx, LineFilter{Symbol: "BINANCE:BTCUSDT"}); len(got) != 0 {
		t.Errorf("other symbol = %d rows", len(got))
	}
	if got, _ := s.ListLines(ctx, LineFilter{TF: "1d"}); len(got) != 0 {
		t.Errorf("other tf = %d rows", len(got))
	}

	retired, err := s.RetireLine(ctx, tr.ID)
	if err != nil || retired.RetiredAt == nil || retired.RetiredAt.Before(retired.CreatedAt) {
		t.Fatalf("retire = %+v, %v", retired, err)
	}
	// Retire changed nothing but retired_at.
	retiredAt := *retired.RetiredAt
	retired.RetiredAt = nil
	if retired.ID != tr.ID || !retired.CreatedAt.Equal(tr.CreatedAt) || retired.Kind != tr.Kind || len(retired.Anchors) != 2 ||
		retired.Anchors[0] != tr.Anchors[0] || retired.Anchors[1] != tr.Anchors[1] || *retired.Label != *tr.Label {
		t.Errorf("retired row changed more than retired_at: %+v vs %+v", retired, tr)
	}
	if got, _ := s.ListLines(ctx, LineFilter{}); len(got) != 3 {
		t.Errorf("active after retire = %d, want 3", len(got))
	}
	if got, _ := s.ListLines(ctx, LineFilter{IncludeRetired: true}); len(got) != 4 {
		t.Errorf("with retired = %d, want 4", len(got))
	}
	if got, _ := s.ListLines(ctx, LineFilter{Limit: 2}); len(got) != 2 {
		t.Errorf("limit = %d", len(got))
	}

	if _, err := s.RetireLine(ctx, tr.ID); !errors.Is(err, ErrLineRetired) {
		t.Errorf("second retire: err = %v, want ErrLineRetired", err)
	}
	if _, err := s.RetireLine(ctx, 999999); !errors.Is(err, ErrLineNotFound) {
		t.Errorf("unknown id: err = %v, want ErrLineNotFound", err)
	}
	if again := mustRetired(t, s, tr.ID); !again.Equal(retiredAt) {
		t.Errorf("a refused second retire moved retired_at: %v, was %v", again, retiredAt)
	}
}

func mustRetired(t *testing.T, s *Store, id int64) *time.Time {
	t.Helper()
	var at *time.Time
	if err := s.pool.QueryRow(context.Background(), "SELECT retired_at FROM factortrail.chart_lines WHERE id = $1", id).Scan(&at); err != nil || at == nil {
		t.Fatalf("retired_at of %d: %v, %v", id, at, err)
	}
	return at
}

// Insert and retire are the only mutations: every other UPDATE, a DELETE and a
// TRUNCATE are refused by the triggers, also with a row present and also under
// session_replication_role = replica.
func TestLineTableAllowsNoOtherMutation(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	for name, sql := range map[string]string{"delete": "DELETE FROM factortrail.chart_lines", "truncate": "TRUNCATE factortrail.chart_lines"} {
		if _, err := s.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "insert and retire only") {
			t.Errorf("empty table %s: err = %v, want refusal", name, err)
		}
	}
	row, err := s.InsertLine(ctx, channelLine())
	if err != nil {
		t.Fatal(err)
	}
	// Each column change is paired with a retire, so the refusal can only come
	// from the trigger's comparison of the other columns, not from its first
	// check that retired_at is being set.
	const retire = ", retired_at = clock_timestamp()"
	updates := map[string]string{
		"label":            "UPDATE factortrail.chart_lines SET label = 'x'" + retire,
		"price":            "UPDATE factortrail.chart_lines SET p1 = 1" + retire,
		"price scale only": "UPDATE factortrail.chart_lines SET p1 = 100.500" + retire,
		"second price":     "UPDATE factortrail.chart_lines SET p2 = 109" + retire,
		"third price":      "UPDATE factortrail.chart_lines SET p3 = 111" + retire,
		"anchor time":      "UPDATE factortrail.chart_lines SET t1 = t1 - interval '1 hour'" + retire,
		"second time":      "UPDATE factortrail.chart_lines SET t2 = t2 + interval '1 hour'" + retire,
		"third time":       "UPDATE factortrail.chart_lines SET t3 = t3 + interval '1 hour'" + retire,
		"symbol":           "UPDATE factortrail.chart_lines SET symbol = 'UPBIT:ETHKRW'" + retire,
		"tf":               "UPDATE factortrail.chart_lines SET tf = '4h'" + retire,
		"kind":             "UPDATE factortrail.chart_lines SET kind = 'trend', t3 = NULL, p3 = NULL" + retire,
		"created_at":       "UPDATE factortrail.chart_lines SET created_at = created_at - interval '1 day'" + retire,
		"retire and label": "UPDATE factortrail.chart_lines SET retired_at = now(), label = 'x'",
		"label only":       "UPDATE factortrail.chart_lines SET label = 'x'",
		"no-op":            "UPDATE factortrail.chart_lines SET label = label",
		"delete":           "DELETE FROM factortrail.chart_lines",
		"truncate":         "TRUNCATE factortrail.chart_lines",
		"replica delete":   "BEGIN; SET LOCAL session_replication_role = replica; DELETE FROM factortrail.chart_lines; COMMIT",
	}
	for name, sql := range updates {
		if _, err := s.pool.Exec(ctx, sql); err == nil {
			t.Errorf("%s succeeded", name)
		}
	}
	var label *string
	var retired *time.Time
	var p1 string
	if err := s.pool.QueryRow(ctx, "SELECT label, retired_at, p1::text FROM factortrail.chart_lines WHERE id = $1", row.ID).Scan(&label, &retired, &p1); err != nil ||
		label == nil || *label != "채널" || retired != nil || p1 != "100.50" {
		t.Fatalf("row after refused statements: %v %v %v, %v", label, retired, p1, err)
	}

	// A plain retire through raw SQL works and is stamped by the server: a
	// client-supplied retired_at is replaced.
	if _, err := s.pool.Exec(ctx, "UPDATE factortrail.chart_lines SET retired_at = '2000-01-01T00:00:00Z' WHERE id = $1", row.ID); err != nil {
		t.Fatalf("raw retire: %v", err)
	}
	if at := mustRetired(t, s, row.ID); at.Year() < 2026 {
		t.Errorf("client-supplied retired_at survived: %v", at)
	}
	// After a retire nothing changes, including a second retire and an un-retire.
	for name, sql := range map[string]string{
		"retire again": "UPDATE factortrail.chart_lines SET retired_at = now()",
		"un-retire":    "UPDATE factortrail.chart_lines SET retired_at = NULL",
		"label":        "UPDATE factortrail.chart_lines SET label = 'x'",
	} {
		if _, err := s.pool.Exec(ctx, sql); err == nil {
			t.Errorf("after retire, %s succeeded", name)
		}
	}
}

func TestLineConstraintsAreEnforcedByTheDatabase(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	const insert = `INSERT INTO factortrail.chart_lines (symbol, tf, kind, t1, p1, t2, p2, t3, p3, label) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`
	t0, t1, t2 := lineBase, lineBase.Add(4*time.Hour), lineBase.Add(2*time.Hour)
	type args struct {
		symbol, tf, kind string
		t1               time.Time
		p1               string
		t2               *time.Time
		p2               *string
		t3               *time.Time
		p3               *string
		label            *string
	}
	str := func(s string) *string { return &s }
	at := func(t time.Time) *time.Time { return &t }
	ok := args{"UPBIT:BTCKRW", "1h", "trend", t0, "100", at(t1), str("108"), nil, nil, nil}
	cases := map[string]struct {
		mutate func(*args)
		want   string
	}{
		"symbol": {func(a *args) { a.symbol = "btc" }, "chart_lines_symbol"},
		"tf":     {func(a *args) { a.tf = "5m" }, "chart_lines_tf"},
		// Postgres checks CHECK constraints in name order and reports the first
		// that fails: an unknown kind fails both, and "anchors" sorts before "kind".
		"kind":                    {func(a *args) { a.kind = "ray" }, "chart_lines_anchors"},
		"horizontal with second":  {func(a *args) { a.kind = "horizontal" }, "chart_lines_anchors"},
		"trend without second":    {func(a *args) { a.t2, a.p2 = nil, nil }, "chart_lines_anchors"},
		"trend with third":        {func(a *args) { a.t3, a.p3 = at(t2), str("1") }, "chart_lines_anchors"},
		"channel without third":   {func(a *args) { a.kind = "channel" }, "chart_lines_anchors"},
		"half an anchor":          {func(a *args) { a.p2 = nil }, "chart_lines_anchors"},
		"zero price":              {func(a *args) { a.p1 = "0" }, "chart_lines_prices"},
		"negative second price":   {func(a *args) { a.p2 = str("-3") }, "chart_lines_prices"},
		"unaligned t1":            {func(a *args) { a.t1 = t0.Add(time.Minute) }, "chart_lines_aligned"},
		"unaligned t2":            {func(a *args) { a.t2 = at(t1.Add(time.Second)) }, "chart_lines_aligned"},
		"t2 not after t1":         {func(a *args) { a.t2 = at(t0) }, "chart_lines_order"},
		"t2 before t1":            {func(a *args) { a.t2 = at(t0.Add(-time.Hour)) }, "chart_lines_order"},
		"channel on the line":     {func(a *args) { a.kind, a.t3, a.p3 = "channel", at(t2), str("104") }, "chart_lines_channel_width"},
		"empty label":             {func(a *args) { a.label = str("") }, "chart_lines_label"},
		"long label":              {func(a *args) { a.label = str(strings.Repeat("x", 201)) }, "chart_lines_label"},
		"unaligned channel third": {func(a *args) { a.kind, a.t3, a.p3 = "channel", at(t2.Add(time.Minute)), str("110") }, "chart_lines_aligned"},
	}
	for name, tc := range cases {
		a := ok
		tc.mutate(&a)
		_, err := s.pool.Exec(ctx, insert, a.symbol, a.tf, a.kind, a.t1, a.p1, a.t2, a.p2, a.t3, a.p3, a.label)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %s", name, err, tc.want)
		}
	}
	if _, err := s.pool.Exec(ctx, insert, ok.symbol, ok.tf, ok.kind, ok.t1, ok.p1, ok.t2, ok.p2, ok.t3, ok.p3, ok.label); err != nil {
		t.Errorf("the valid control row was refused: %v", err)
	}
}

// A client-supplied created_at or retired_at on insert is replaced: a line is
// always created active, at the server's now.
func TestLineInsertIsStampedByTheServer(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	var created time.Time
	var retired *time.Time
	err := s.pool.QueryRow(ctx, `INSERT INTO factortrail.chart_lines (created_at, retired_at, symbol, tf, kind, t1, p1)
		VALUES ('2000-01-01T00:00:00Z', '2000-01-02T00:00:00Z', 'UPBIT:BTCKRW', '1h', 'horizontal', $1, 5)
		RETURNING created_at, retired_at`, lineBase).Scan(&created, &retired)
	if err != nil {
		t.Fatal(err)
	}
	if created.Year() < 2026 || retired != nil {
		t.Errorf("created_at %v retired_at %v: client values survived", created, retired)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO factortrail.chart_lines (id, symbol, tf, kind, t1, p1) VALUES (77, 'UPBIT:BTCKRW', '1h', 'horizontal', $1, 5)`, lineBase); err == nil {
		t.Error("a client-chosen id was accepted")
	}
}

// The role `serve` uses gets SELECT and INSERT, and UPDATE on retired_at only:
// it can draw and retire, and nothing else, even without the triggers' help
// for the columns.
func TestServeRoleCanDrawAndRetireOnly(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	role := "ft_lines_" + hex.EncodeToString(buf)
	for _, sql := range []string{
		"CREATE ROLE " + role + " NOLOGIN",
		"GRANT USAGE ON SCHEMA factortrail TO " + role,
		"GRANT SELECT, INSERT ON factortrail.chart_lines TO " + role,
		"GRANT UPDATE (retired_at) ON factortrail.chart_lines TO " + role,
		"GRANT USAGE ON ALL SEQUENCES IN SCHEMA factortrail TO " + role,
	} {
		if _, err := s.pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	t.Cleanup(func() {
		_, _ = s.pool.Exec(ctx, "DROP OWNED BY "+role)
		_, _ = s.pool.Exec(ctx, "DROP ROLE IF EXISTS "+role)
	})
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SET ROLE "+role); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(ctx, "RESET ROLE") //nolint:errcheck

	var id int64
	if err := conn.QueryRow(ctx, `INSERT INTO factortrail.chart_lines (symbol, tf, kind, t1, p1) VALUES ('UPBIT:BTCKRW', '1h', 'horizontal', $1, 5) RETURNING id`, lineBase).Scan(&id); err != nil {
		t.Fatalf("serve role insert: %v", err)
	}
	// The table-level SELECT, INSERT grant also covers the new replay_as_of
	// column: no extra GRANT is needed to store a replay line.
	var replayID int64
	replayAsOf := lineBase.Add(2 * time.Hour)
	if err := conn.QueryRow(ctx, `INSERT INTO factortrail.chart_lines (symbol, tf, kind, t1, p1, replay_as_of)
		VALUES ('UPBIT:BTCKRW', '1h', 'horizontal', $1, 5, $2) RETURNING id`, lineBase, replayAsOf).Scan(&replayID); err != nil {
		t.Fatalf("serve role replay insert: %v", err)
	}
	for name, sql := range map[string]string{
		"update label":    "UPDATE factortrail.chart_lines SET label = 'x'",
		"update price":    "UPDATE factortrail.chart_lines SET p1 = 6",
		"delete":          "DELETE FROM factortrail.chart_lines",
		"truncate":        "TRUNCATE factortrail.chart_lines",
		"disable trigger": "ALTER TABLE factortrail.chart_lines DISABLE TRIGGER chart_lines_retire_only",
		"disable all":     "ALTER TABLE factortrail.chart_lines DISABLE TRIGGER ALL",
		"drop trigger":    "DROP TRIGGER chart_lines_no_delete ON factortrail.chart_lines",
	} {
		if _, err := conn.Exec(ctx, sql); err == nil {
			t.Errorf("serve role %s succeeded", name)
		}
	}
	if _, err := conn.Exec(ctx, "UPDATE factortrail.chart_lines SET retired_at = clock_timestamp() WHERE id = $1", id); err != nil {
		t.Fatalf("serve role retire: %v", err)
	}
	var n int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM factortrail.chart_lines WHERE retired_at IS NOT NULL").Scan(&n); err != nil || n != 1 {
		t.Fatalf("retired rows = %d, %v; want 1", n, err)
	}
	if _, err := conn.Exec(ctx, "UPDATE factortrail.chart_lines SET retired_at = clock_timestamp() WHERE id = $1", replayID); err != nil {
		t.Fatalf("serve role replay retire: %v", err)
	}
	var replayAt *time.Time
	if err := conn.QueryRow(ctx, "SELECT replay_as_of FROM factortrail.chart_lines WHERE id = $1", replayID).Scan(&replayAt); err != nil || replayAt == nil || !replayAt.Equal(replayAsOf) {
		t.Fatalf("serve role replay_as_of = %v, %v; want %v", replayAt, err, replayAsOf)
	}
}

func TestLineReplayFiltersBeforeLimit(t *testing.T) {
	store := migrated(t)
	ctx := context.Background()
	line := Line{Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: KindHorizontal, Anchors: []Anchor{anchorAt(0, "100")}}
	historical, err := store.InsertLine(ctx, line)
	if err != nil {
		t.Fatal(err)
	}
	retired, err := store.InsertLine(ctx, line)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RetireLine(ctx, retired.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InsertLine(ctx, channelLine()); err != nil {
		t.Fatal(err)
	}
	var cutoff time.Time
	if err := store.pool.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&cutoff); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RetireLine(ctx, historical.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `INSERT INTO factortrail.chart_lines (symbol, tf, kind, t1, p1)
		SELECT $1, '1h', 'horizontal', $2, 100 FROM generate_series(1, $3::int)`,
		line.Symbol, line.Anchors[0].At, MaxListLimit); err != nil {
		t.Fatal(err)
	}
	through := anchorAt(1, "").At
	rows, err := store.ListLines(ctx, LineFilter{
		Symbol: line.Symbol, TF: line.TF, Limit: MaxListLimit, AsOf: &cutoff, AnchorsThrough: &through,
	})
	if err != nil || len(rows) != 1 || rows[0].ID != historical.ID {
		t.Fatalf("historical lines = %+v, %v; want #%d only", rows, err, historical.ID)
	}
}

func TestLineReplayModeAsOfAndJudgingTime(t *testing.T) {
	store := migrated(t)
	ctx := context.Background()
	liveLine := Line{Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: KindHorizontal, Anchors: []Anchor{anchorAt(1, "100")}}
	live, err := store.InsertLine(ctx, liveLine)
	if err != nil || live.ReplayAsOf != nil {
		t.Fatalf("live insert = %+v, %v", live, err)
	}
	asOf := lineBase.Add(2 * time.Hour)
	replayLine := Line{Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: KindHorizontal, Anchors: []Anchor{anchorAt(1, "101")}, ReplayAsOf: &asOf}
	replay, err := store.InsertLine(ctx, replayLine)
	if err != nil || replay.ReplayAsOf == nil || !replay.ReplayAsOf.Equal(asOf) || !replay.CreatedAt.After(asOf) {
		t.Fatalf("replay insert = %+v, %v", replay, err)
	}
	for name, tc := range map[string]struct {
		filter LineFilter
		want   []int64
	}{
		"default live": {LineFilter{}, []int64{live.ID}},
		"live":         {LineFilter{Mode: LineModeLive}, []int64{live.ID}},
		"replay":       {LineFilter{Mode: LineModeReplay}, []int64{replay.ID}},
		"all":          {LineFilter{Mode: LineModeAll}, []int64{replay.ID, live.ID}},
	} {
		rows, err := store.ListLines(ctx, tc.filter)
		if err != nil || len(rows) != len(tc.want) {
			t.Errorf("%s = %+v, %v; want ids %v", name, rows, err, tc.want)
		}
		for i, id := range tc.want {
			if i < len(rows) && rows[i].ID != id {
				t.Errorf("%s row %d id = %d, want %d", name, i, rows[i].ID, id)
			}
		}
	}
	// The list's AsOf cutoff uses replay_as_of for a replay line: the cutoff
	// after as_of but before the server save time selects only the replay line.
	cutoff := asOf.Add(time.Hour)
	rows, err := store.ListLines(ctx, LineFilter{Mode: LineModeAll, AsOf: &cutoff})
	if err != nil || len(rows) != 1 || rows[0].ID != replay.ID {
		t.Fatalf("as_of list = %+v, %v; want replay #%d only", rows, err, replay.ID)
	}
	// replay_as_of is immutable: a change paired with a retire is refused.
	if _, err := store.pool.Exec(ctx, `UPDATE factortrail.chart_lines SET replay_as_of = replay_as_of - interval '1 minute', retired_at = clock_timestamp() WHERE id = $1`, replay.ID); err == nil || !strings.Contains(err.Error(), "insert and retire only") {
		t.Fatalf("update replay_as_of: err = %v, want refusal", err)
	}
	// Raw inserts outside the past or with anchors after as_of fail the check.
	future := time.Now().Add(24 * time.Hour)
	for name, args := range map[string]struct {
		replayAt *time.Time
		t1       time.Time
	}{
		"before 2017":        {func() *time.Time { v := time.Date(2016, 12, 31, 23, 59, 59, 0, time.UTC); return &v }(), lineBase},
		"future":             {&future, lineBase},
		"anchor after as_of": {&asOf, lineBase.Add(3 * time.Hour)},
	} {
		_, err := store.pool.Exec(ctx, `INSERT INTO factortrail.chart_lines (symbol, tf, kind, t1, p1, replay_as_of)
			VALUES ('UPBIT:BTCKRW', '1h', 'horizontal', $1, 5, $2)`, args.t1, args.replayAt)
		if err == nil || !strings.Contains(err.Error(), "chart_lines_replay_as_of") {
			t.Errorf("%s: err = %v, want chart_lines_replay_as_of", name, err)
		}
	}
}
