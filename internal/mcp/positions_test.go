package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type memPositions struct {
	rows    []predictions.PositionEventRow
	filters []predictions.PositionFilter
	err     error
}

func (m *memPositions) ListPositions(_ context.Context, f predictions.PositionFilter) ([]predictions.PositionEventRow, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	m.filters = append(m.filters, f)
	return m.rows, m.err
}

type minuteBars map[time.Time]chartapi.Bar

func (m minuteBars) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	var out chartapi.Response
	for t := q.From; t.Before(q.To); t = t.Add(time.Minute) {
		if b, ok := m[t]; ok {
			b := b
			out.Bars = append(out.Bars, chartapi.BarStatus{Time: t, Status: chartapi.StatusConfirmed, Bar: &b})
		} else {
			out.Bars = append(out.Bars, chartapi.BarStatus{Time: t, Status: chartapi.StatusNoTrade})
		}
	}
	return out, nil
}

var posDay = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

func posRows() []predictions.PositionEventRow {
	row := func(id int64, at time.Duration, typ string, f func(*predictions.PositionEventRow)) predictions.PositionEventRow {
		r := predictions.PositionEventRow{ID: id, PositionID: 1, CreatedAt: posDay.Add(at), Type: typ, Actor: "op@example.com", ChartMarket: "binance", Symbol: "BINANCE:BTCUSDT", TF: "12h"}
		if f != nil {
			f(&r)
		}
		return r
	}
	return []predictions.PositionEventRow{
		row(1, 10*time.Hour+30*time.Second, predictions.EventOpen, func(r *predictions.PositionEventRow) {
			r.Side, r.Quantity, r.EntryKind = "short", "1", "limit"
			r.Ladder = []predictions.LadderLevel{{Price: "100", Weight: "0.5"}, {Price: "98", Weight: "0.5"}}
		}),
		row(2, 10*time.Hour+31*time.Second, predictions.EventStopSet, func(r *predictions.PositionEventRow) { r.Price = "104" }),
		row(3, 10*time.Hour+32*time.Second, predictions.EventTargetSet, func(r *predictions.PositionEventRow) { r.Price = "90" }),
	}
}

func TestPositionListIsListedOnlyWithAStore(t *testing.T) {
	without := toolNamesOf(t, predServer(t, Options{Retro: &fakeRetro{}, Predictions: &memStore{}}))
	with := toolNamesOf(t, predServer(t, Options{Retro: &fakeRetro{}, Predictions: &memStore{}, Positions: &memPositions{}}))
	if len(with) != len(without)+1 {
		t.Fatalf("tools with store = %d, without = %d", len(with), len(without))
	}
	found := false
	for _, n := range with {
		found = found || n == "position_list"
	}
	if !found {
		t.Errorf("position_list missing from %v", with)
	}
	for _, n := range without {
		if n == "position_list" {
			t.Error("position_list listed without a store")
		}
	}
	// There is no write tool: positions are written from the board only.
	for _, n := range with {
		if strings.HasPrefix(n, "position_") && n != "position_list" {
			t.Errorf("unexpected position tool %s", n)
		}
	}
}

type positionsOut struct {
	Count     int    `json:"count"`
	FillsFrom string `json:"fills_from"`
	Positions []struct {
		Status string `json:"status"`
		Filled string `json:"filled"`
		AvgIn  string `json:"avg_entry"`
		Fills  []struct {
			At        time.Time `json:"at"`
			Kind      string    `json:"kind"`
			Price     string    `json:"price"`
			Ambiguous bool      `json:"ambiguous"`
		} `json:"fills"`
		Events []struct {
			Type  string `json:"type"`
			Actor string `json:"actor"`
		} `json:"events"`
	} `json:"positions"`
}

func TestPositionListReturnsEventsAndServerDecidedFills(t *testing.T) {
	nowFunc = func() time.Time { return posDay.Add(12 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	store := &memPositions{rows: posRows()}
	bars := minuteBars{
		posDay.Add(10*time.Hour + 5*time.Minute): {Open: "97.5", High: "100", Low: "97", Close: "99.5"},  // through 98; only touches 100: that rung is no fill
		posDay.Add(10*time.Hour + 6*time.Minute): {Open: "99.5", High: "101", Low: "99", Close: "100.5"}, // trades through 100
	}
	s := predServer(t, Options{Positions: store, Chart: bars})
	r := s.call(t, "position_list", map[string]any{"symbol": "BINANCE:BTCUSDT", "position_id": 1, "limit": 5})
	if r.IsError {
		t.Fatal(r.text())
	}
	if f := store.filters[0]; f.Symbol != "BINANCE:BTCUSDT" || f.PositionID != 1 || f.Limit != 5 {
		t.Errorf("filter = %+v", f)
	}
	var out positionsOut
	if err := json.Unmarshal(r.StructuredContent, &out); err != nil {
		t.Fatal(err)
	}
	if out.Count != 1 || len(out.Positions) != 1 {
		t.Fatalf("out = %s", r.StructuredContent)
	}
	p := out.Positions[0]
	if len(p.Events) != 3 || p.Events[0].Actor != "op@example.com" || p.Events[0].Type != "open" {
		t.Errorf("events = %+v", p.Events)
	}
	at := func(m int) time.Time { return posDay.Add(10*time.Hour + time.Duration(m)*time.Minute) }
	if len(p.Fills) != 2 || p.Status != "open" ||
		p.Fills[0].Kind != "entry" || p.Fills[0].Price != "98" || !p.Fills[0].At.Equal(at(5)) ||
		p.Fills[1].Kind != "entry" || p.Fills[1].Price != "100" || !p.Fills[1].At.Equal(at(6)) {
		t.Errorf("fills = %+v status %s; want 98 at 10:05 and 100 at 10:06 (the touch of 100 at 10:05 is no fill)", p.Fills, p.Status)
	}
	if !strings.Contains(out.FillsFrom, "1m bars") {
		t.Errorf("fills_from = %q", out.FillsFrom)
	}
}

func TestPositionListWithoutBarsSaysNoFillWasDecided(t *testing.T) {
	s := predServer(t, Options{Positions: &memPositions{rows: posRows()}})
	r := s.call(t, "position_list", map[string]any{})
	if r.IsError {
		t.Fatal(r.text())
	}
	var out positionsOut
	if err := json.Unmarshal(r.StructuredContent, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Positions) != 1 || len(out.Positions[0].Fills) != 0 || !strings.Contains(out.FillsFrom, "no fill was decided") {
		t.Errorf("out = %s", r.StructuredContent)
	}
}

func TestPositionListRefusalsAndStoreFailure(t *testing.T) {
	s := predServer(t, Options{Positions: &memPositions{}})
	for _, args := range []map[string]any{{"symbol": "btc"}, {"limit": 0}, {"limit": 101}, {"position_id": 0}} {
		if r := s.call(t, "position_list", args); !r.IsError {
			t.Errorf("%v accepted", args)
		}
	}
	down := predServer(t, Options{Positions: &memPositions{err: errors.New("db down")}})
	r := down.call(t, "position_list", map[string]any{})
	if !r.IsError || strings.Contains(r.text(), "db down") {
		t.Errorf("store failure = %v %q", r.IsError, r.text())
	}
}
