package predictions

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
)

func dbOpen() PositionEvent {
	e := openEvent()
	e.Symbol, e.ChartMarket = "BINANCE:BTCUSDT", "binance"
	return e
}

func dbLater(id int64, typ string) PositionEvent {
	e := later(typ)
	e.PositionID = id
	return e
}

func TestPositionEventsRoundTrip(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	stop := dbLater(0, EventStopSet)
	stop.Price = "51100.24"
	target := dbLater(0, EventTargetSet)
	target.Price = "46191"
	before := time.Now()
	rows, err := s.AppendPositionEvents(ctx, []PositionEvent{dbOpen(), stop, target})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].PositionID != rows[0].ID || rows[1].PositionID != rows[0].ID || rows[2].PositionID != rows[0].ID {
		t.Fatalf("rows = %+v, want one position chain", rows)
	}
	if rows[0].Actor != "op@example.com" || rows[0].ChartMarket != "binance" || rows[0].Symbol != "BINANCE:BTCUSDT" || rows[0].TF != "1h" {
		t.Errorf("open row = %+v", rows[0])
	}
	if rows[0].CreatedAt.Before(before.Add(-time.Minute)) || rows[0].CreatedAt.After(time.Now().Add(time.Minute)) || !rows[1].CreatedAt.After(rows[0].CreatedAt.Add(-time.Nanosecond)) {
		t.Errorf("created_at = %v %v: not the server's clock in order", rows[0].CreatedAt, rows[1].CreatedAt)
	}
	// Exact decimals come back as written, never as floats.
	if got := rows[0].Ladder; len(got) != 3 || got[0].Price != "50433.05" || got[1].Price != "49507.815" || got[2].Weight != "0.5" || rows[0].Quantity != "0.5" {
		t.Errorf("ladder = %+v quantity %s", got, rows[0].Quantity)
	}
	if rows[1].Price != "51100.24" || rows[2].Price != "46191" {
		t.Errorf("prices = %q %q", rows[1].Price, rows[2].Price)
	}

	// A second position, then a list newest first with each chain in order.
	second, err := s.AppendPositionEvents(ctx, []PositionEvent{func() PositionEvent { e := dbOpen(); e.Side = SideLong; e.Actor = "other@example.com"; return e }()})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := s.ListPositions(ctx, PositionFilter{Symbol: "BINANCE:BTCUSDT"})
	if err != nil || len(listed) != 4 || listed[0].PositionID != second[0].ID || listed[1].PositionID != rows[0].ID || listed[3].Type != EventTargetSet {
		t.Fatalf("list = %+v, %v", listed, err)
	}
	owned, err := s.ListPositions(ctx, PositionFilter{Actor: "op@example.com"})
	if err != nil || len(owned) != 3 || owned[0].Actor != "op@example.com" {
		t.Fatalf("owner-filtered list = %+v, %v", owned, err)
	}
	other, err := s.ListPositions(ctx, PositionFilter{Actor: "other@example.com"})
	if err != nil || len(other) != 1 || other[0].PositionID != second[0].ID {
		t.Fatalf("other owner list = %+v, %v", other, err)
	}
	allOwned, err := s.ListPositionsByActor(ctx, "op@example.com")
	if err != nil || len(allOwned) != 3 {
		t.Fatalf("all owner positions = %+v, %v", allOwned, err)
	}
	one, err := s.ListPositions(ctx, PositionFilter{PositionID: rows[0].ID})
	if err != nil || len(one) != 3 {
		t.Fatalf("one position = %d rows, %v", len(one), err)
	}
	if got, _ := s.ListPositions(ctx, PositionFilter{Symbol: "UPBIT:BTCKRW"}); len(got) != 0 {
		t.Errorf("other symbol = %d rows", len(got))
	}
	if got, _ := s.ListPositions(ctx, PositionFilter{Limit: 1}); len(got) != 1 || got[0].PositionID != second[0].ID {
		t.Errorf("limit 1 = %+v", got)
	}
}

func TestPositionEventRefusals(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	open, err := s.AppendPositionEvents(ctx, []PositionEvent{dbOpen()})
	if err != nil {
		t.Fatal(err)
	}
	id := open[0].ID
	rejected := func(name string, err error, constraint string) {
		t.Helper()
		var r *Rejected
		if !errors.As(err, &r) || r.Constraint != constraint {
			t.Errorf("%s: err = %v, want rejection by %s", name, err, constraint)
		}
	}
	// An event on a position that is not an open event, or of another symbol.
	_, err = s.AppendPositionEvents(ctx, []PositionEvent{dbLater(id+99, EventClose)})
	rejected("unknown position", err, "position_events_open_ref")
	other := dbLater(id, EventClose)
	other.Symbol, other.ChartMarket = "UPBIT:BTCKRW", "upbit"
	_, err = s.AppendPositionEvents(ctx, []PositionEvent{other})
	rejected("other symbol", err, "position_events_open_ref")
	// An open event may name the trade plan it started from, and only a plan that exists.
	ghost := dbOpen()
	ghost.PlanID = 999999
	_, err = s.AppendPositionEvents(ctx, []PositionEvent{ghost})
	rejected("unknown plan", err, "position_events_plan_ref")
	plan, err := s.InsertPlan(ctx, dbPlan(time.Now().UTC().Add(-time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	fromPlan := dbOpen()
	fromPlan.PlanID = plan.ID
	if rows, err := s.AppendPositionEvents(ctx, []PositionEvent{fromPlan}); err != nil || rows[0].PlanID != plan.ID {
		t.Fatalf("open from a plan: %+v, %v", rows, err)
	}
	// Nothing follows a close.
	if _, err := s.AppendPositionEvents(ctx, []PositionEvent{dbLater(id, EventClose)}); err != nil {
		t.Fatal(err)
	}
	stop := dbLater(id, EventStopSet)
	stop.Price = "51000"
	_, err = s.AppendPositionEvents(ctx, []PositionEvent{stop})
	rejected("after close", err, "position_events_after_close")
	// The Go checks refuse before the database is reached.
	if _, err := s.AppendPositionEvents(ctx, []PositionEvent{dbLater(id, "flip")}); !errors.Is(err, ErrInvalid) {
		t.Errorf("invalid event: %v", err)
	}
	// A failed batch writes nothing: the open is rolled back with the bad stop.
	bad := dbLater(0, EventStopSet)
	bad.Price = "0"
	if _, err := s.AppendPositionEvents(ctx, []PositionEvent{dbOpen(), bad}); err == nil {
		t.Fatal("batch with an invalid stop accepted")
	}
	if got, _ := s.ListPositions(ctx, PositionFilter{}); len(got) != 3 {
		t.Errorf("rows after the failed batch = %d, want the first position's 2 and the plan one's 1", len(got))
	}
}

// The CHECKs hold for a client that bypasses the Go validation.
func TestPositionEventChecksAndClockStamp(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	const cols = "(type, actor, chart_market, symbol, tf, side, quantity, entry_kind, ladder_prices, ladder_weights"
	good := "'open', 'a', 'binance', 'BINANCE:BTCUSDT', '1h', 'long', 1, 'limit', '{100,90}', '{0.5,0.5}'"
	if _, err := s.pool.Exec(ctx, "INSERT INTO factortrail.position_events (created_at, position_id, "+cols[1:]+") VALUES ('2001-01-01', 999, "+good+")"); err != nil {
		t.Fatalf("client-stamped open: %v", err)
	}
	var created time.Time
	var position, id int64
	if err := s.pool.QueryRow(ctx, "SELECT created_at, position_id, id FROM factortrail.position_events").Scan(&created, &position, &id); err != nil {
		t.Fatal(err)
	}
	if created.Year() < 2026 || position != id {
		t.Errorf("created_at %v position_id %d id %d: the client stamp was not replaced", created, position, id)
	}
	bad := map[string]string{
		"position_events_shape":        "'open', 'a', 'binance', 'BINANCE:BTCUSDT', '1h', 'long', 1, 'limit', '{100,90}', '{0.5,0.4}'",
		"position_events_chart_market": "'open', 'a', 'upbit', 'BINANCE:BTCUSDT', '1h', 'long', 1, 'market', NULL, NULL",
		"position_events_tf":           "'open', 'a', 'binance', 'BINANCE:BTCUSDT', '5m', 'long', 1, 'market', NULL, NULL",
		"position_events_actor":        "'open', '', 'binance', 'BINANCE:BTCUSDT', '1h', 'long', 1, 'market', NULL, NULL",
	}
	for constraint, values := range bad {
		_, err := s.pool.Exec(ctx, "INSERT INTO factortrail.position_events "+cols+") VALUES ("+values+")")
		if err == nil || !strings.Contains(err.Error(), constraint) {
			t.Errorf("%s: err = %v", constraint, err)
		}
	}
	later := func(cols, vals string) string {
		return "INSERT INTO factortrail.position_events (position_id, type, actor, chart_market, symbol, tf" + cols + ") VALUES (" + itoa(id) + ", " + vals + ")"
	}
	const ident = "'a', 'binance', 'BINANCE:BTCUSDT', '1h'"
	shapes := []struct{ constraint, sql string }{
		// open without a side, with two sizes, a market entry carrying a ladder
		{"position_events_shape", "INSERT INTO factortrail.position_events (type, actor, chart_market, symbol, tf, quantity, entry_kind) VALUES ('open', " + ident + ", 1, 'market')"},
		{"position_events_shape", "INSERT INTO factortrail.position_events (type, actor, chart_market, symbol, tf, side, quantity, notional, entry_kind) VALUES ('open', " + ident + ", 'long', 1, 5, 'market')"},
		{"position_events_shape", "INSERT INTO factortrail.position_events (type, actor, chart_market, symbol, tf, side, quantity, entry_kind, ladder_prices, ladder_weights) VALUES ('open', " + ident + ", 'long', 1, 'market', '{1}', '{1}')"},
		// later events: a stop without a price, a partial of everything, a close carrying a side
		{"position_events_shape", later("", "'stop_set', "+ident)},
		{"position_events_shape", later(", price, fraction", "'take_partial', "+ident+", 1, 1")},
		{"position_events_open_columns", later(", side", "'close', "+ident+", 'long'")},
	}
	for _, c := range shapes {
		if _, err := s.pool.Exec(ctx, c.sql); err == nil || !strings.Contains(err.Error(), c.constraint) {
			t.Errorf("%s: err = %v, want %s", c.sql, err, c.constraint)
		}
	}
}

func itoa(n int64) string {
	b := []byte{}
	if n == 0 {
		return "0"
	}
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// The serve role holds SELECT and INSERT and nothing else (docs/service.md):
// UPDATE, DELETE and TRUNCATE are refused for it, and the triggers refuse them
// for the owner too.
func TestPositionEventsAreAppendOnlyForTheServeRole(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	if _, err := s.AppendPositionEvents(ctx, []PositionEvent{dbOpen()}); err != nil {
		t.Fatal(err)
	}
	// The owner's own UPDATE, DELETE and TRUNCATE hit the append-only trigger.
	for _, sql := range []string{
		"UPDATE factortrail.position_events SET note = 'x'",
		"DELETE FROM factortrail.position_events",
		"TRUNCATE factortrail.position_events",
	} {
		if _, err := s.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("owner %q: err = %v, want the append-only trigger", sql, err)
		}
	}

	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	role := "ft_serve_" + hex.EncodeToString(buf)
	for _, sql := range []string{
		"CREATE ROLE " + role + " NOLOGIN",
		"GRANT USAGE ON SCHEMA factortrail TO " + role,
		"GRANT SELECT, INSERT ON factortrail.position_events TO " + role,
		"GRANT SELECT ON factortrail.trade_plans TO " + role,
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

	// It can append a whole chain (the stamp trigger and the ladder CHECK run for it) and read it.
	if _, err := conn.Exec(ctx, `INSERT INTO factortrail.position_events
		(type, actor, chart_market, symbol, tf, side, quantity, entry_kind, ladder_prices, ladder_weights)
		VALUES ('open', 'serve@example.com', 'binance', 'BINANCE:BTCUSDT', '1h', 'short', 2, 'limit', '{50,40}', '{0.25,0.75}')`); err != nil {
		t.Fatalf("serve role opening: %v", err)
	}
	var id int64
	if err := conn.QueryRow(ctx, "SELECT max(id) FROM factortrail.position_events").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO factortrail.position_events (position_id, type, actor, chart_market, symbol, tf, price)
		VALUES (`+itoa(id)+`, 'stop_set', 'serve@example.com', 'binance', 'BINANCE:BTCUSDT', '1h', 60)`); err != nil {
		t.Fatalf("serve role appending: %v", err)
	}
	for _, sql := range []string{
		"UPDATE factortrail.position_events SET note = 'x'",
		"DELETE FROM factortrail.position_events",
		"TRUNCATE factortrail.position_events",
	} {
		if _, err := conn.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("serve role %q: err = %v, want permission denied", sql, err)
		}
	}
	var n int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM factortrail.position_events").Scan(&n); err != nil || n != 3 {
		t.Errorf("rows after the refused changes = %d, %v; want 3", n, err)
	}
}
