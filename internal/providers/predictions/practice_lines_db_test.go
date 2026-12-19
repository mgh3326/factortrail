package predictions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"testing"
	"time"
)

// The serve role holds the grants of docs/service.md for the practice lines
// table and nothing more: SELECT, INSERT and UPDATE (retired_at) only.
func TestServeRoleCanDrawAndRetirePracticeLines(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	role := "ft_practice_lines_" + hex.EncodeToString(buf)
	for _, sql := range []string{
		"CREATE ROLE " + role + " NOLOGIN",
		"GRANT USAGE ON SCHEMA factortrail TO " + role,
		"GRANT SELECT, INSERT ON factortrail.chart_practice_lines TO " + role,
		"GRANT UPDATE (retired_at) ON factortrail.chart_practice_lines TO " + role,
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

	cursor := lineBase.Add(6 * time.Hour)
	var id int64
	if err := conn.QueryRow(ctx, `INSERT INTO factortrail.chart_practice_lines
		(practice_cursor_at, symbol, tf, kind, t1, p1) VALUES ($1, 'UPBIT:BTCKRW', '1h', 'horizontal', $2, 5)
		RETURNING id`, cursor, lineBase).Scan(&id); err != nil {
		t.Fatalf("serve role practice line insert: %v", err)
	}
	var boxID int64
	if err := conn.QueryRow(ctx, `INSERT INTO factortrail.chart_practice_lines
		(practice_cursor_at, symbol, tf, kind, t1, p1, t2, p2) VALUES ($1, 'UPBIT:BTCKRW', '1h', 'box', $2, 10, $3, 8)
		RETURNING id`, cursor, lineBase, lineBase.Add(time.Hour)).Scan(&boxID); err != nil {
		t.Fatalf("serve role practice box insert: %v", err)
	}
	var n int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM factortrail.chart_practice_lines WHERE retired_at IS NULL").Scan(&n); err != nil || n != 2 {
		t.Fatalf("serve role practice read: %d, %v; want 2", n, err)
	}
	for name, sql := range map[string]string{
		"update label":    "UPDATE factortrail.chart_practice_lines SET label = 'x'",
		"update price":    "UPDATE factortrail.chart_practice_lines SET p1 = 6",
		"delete":          "DELETE FROM factortrail.chart_practice_lines",
		"truncate":        "TRUNCATE factortrail.chart_practice_lines",
		"disable trigger": "ALTER TABLE factortrail.chart_practice_lines DISABLE TRIGGER chart_practice_lines_retire_only",
		"disable all":     "ALTER TABLE factortrail.chart_practice_lines DISABLE TRIGGER ALL",
		"drop trigger":    "DROP TRIGGER chart_practice_lines_no_delete ON factortrail.chart_practice_lines",
	} {
		if _, err := conn.Exec(ctx, sql); err == nil {
			t.Errorf("serve role %s succeeded", name)
		}
	}
	if _, err := conn.Exec(ctx, "UPDATE factortrail.chart_practice_lines SET retired_at = clock_timestamp() WHERE id = $1", id); err != nil {
		t.Fatalf("serve role practice retire: %v", err)
	}
	var retiredAt *time.Time
	if err := conn.QueryRow(ctx, "SELECT retired_at FROM factortrail.chart_practice_lines WHERE id = $1", id).Scan(&retiredAt); err != nil || retiredAt == nil {
		t.Fatalf("serve role practice retired_at = %v, %v", retiredAt, err)
	}
}
