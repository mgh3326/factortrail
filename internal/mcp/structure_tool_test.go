package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
)

type structureKlines struct {
	rows         map[string][]binancepublic.Kline
	ignoreCutoff bool
}

func (k *structureKlines) ClosedUntil(_ context.Context, _, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	all := k.rows[tf]
	out := make([]binancepublic.Kline, 0, len(all))
	for _, b := range all {
		if !k.ignoreCutoff && b.Close.After(cutoff) {
			continue
		}
		out = append(out, b)
	}
	if !k.ignoreCutoff && count > 0 && len(out) > count {
		out = out[len(out)-count:]
	}
	return out, nil
}

func klinesOf(start time.Time, step time.Duration, rows ...[4]string) []binancepublic.Kline {
	out := make([]binancepublic.Kline, 0, len(rows))
	for i, r := range rows {
		open := start.Add(time.Duration(i) * step)
		out = append(out, binancepublic.Kline{
			Open: open, Close: open.Add(step),
			O: r[0], H: r[1], L: r[2], C: r[3],
		})
	}
	return out
}

func mainStructureRows() [][4]string {
	return [][4]string{
		barRow("1", "2", "0.9", "1"),
		barRow("1", "3", "1.2", "2"),
		barRow("1", "10.50", "1", "2"),
		barRow("1", "4", "1.3", "3"),
		barRow("1", "2", "1.2", "2"),
		barRow("1", "11.25", "1.4", "9.75"),
	}
}

func dailyTrendRows() [][4]string {
	return [][4]string{
		barRow("2", "3", "2", "3"),
		barRow("2.5", "4", "2.5", "4"),
		barRow("1", "10", "1", "10"),
		barRow("2.5", "4", "2.5", "4"),
		barRow("2.6", "3", "2.6", "3"),
		barRow("2", "20", "2", "20"),
		barRow("3", "5", "3", "5"),
		barRow("3.5", "4", "3.5", "4"),
	}
}

func TestChartStructureUntilReturnsStructureFromClosedBars(t *testing.T) {
	nowFunc = func() time.Time { return structStart.Add(20 * 24 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })

	cutoff := structStart.Add(8 * 24 * time.Hour)
	mainStart := cutoff.Add(-6 * time.Hour)
	fake := &structureKlines{rows: map[string][]binancepublic.Kline{
		"1h": klinesOf(mainStart, time.Hour, mainStructureRows()...),
		"1d": klinesOf(structStart, 24*time.Hour, dailyTrendRows()...),
		"1w": klinesOf(structStart, structureWeek, barRow("1", "2", "1", "1")),
	}}
	s := predServer(t, Options{Predictions: &memStore{}, Klines: fake})
	tr := s.call(t, "chart_structure_until", map[string]any{
		"symbol": "BINANCE:BTCUSDT",
		"tf":     "1h",
		"cutoff": cutoff.Format(time.RFC3339),
	})
	if tr.IsError {
		t.Fatalf("tool error: %s", tr.text())
	}
	var out structureUntilOut
	if err := json.Unmarshal(tr.StructuredContent, &out); err != nil {
		t.Fatal(err)
	}
	if out.Symbol != "BINANCE:BTCUSDT" || out.TF != "1h" || !out.Cutoff.Equal(cutoff) {
		t.Errorf("echo = %s %s %v", out.Symbol, out.TF, out.Cutoff)
	}
	if len(out.Levels.Resistance) != 1 || len(out.Levels.Support) != 0 {
		t.Fatalf("levels = %+v", out.Levels)
	}
	lv := out.Levels.Resistance[0]
	if lv.Price != "10.50" || !lv.PivotTime.Equal(mainStart.Add(2*time.Hour)) ||
		!lv.ConfirmedAt.Equal(mainStart.Add(5*time.Hour)) || lv.Broken || lv.BrokenAt != nil {
		t.Errorf("level = %+v", lv)
	}
	if len(out.Fakeouts) != 1 {
		t.Fatalf("fakeouts = %+v", out.Fakeouts)
	}
	ev := out.Fakeouts[0]
	if !ev.BarTime.Equal(mainStart.Add(5*time.Hour)) || ev.Level != "10.50" || ev.Side != "resistance" || ev.Kind != "one_bar" {
		t.Errorf("fakeout = %+v", ev)
	}
	if len(out.OrderBlocks.Bullish) != 0 || len(out.OrderBlocks.Bearish) != 0 || len(out.Gaps.Bullish) != 0 || len(out.Gaps.Bearish) != 0 {
		t.Errorf("zones = %+v / %+v", out.OrderBlocks, out.Gaps)
	}
	if out.HTFTrend.Daily.Trend != "up" || out.HTFTrend.Daily.CloseAt == nil || !out.HTFTrend.Daily.CloseAt.Equal(cutoff) {
		t.Errorf("daily trend = %+v", out.HTFTrend.Daily)
	}
	if out.HTFTrend.Weekly.Trend != "range" || out.HTFTrend.Weekly.CloseAt == nil || !out.HTFTrend.Weekly.CloseAt.Equal(structStart.Add(7*24*time.Hour)) {
		t.Errorf("weekly trend = %+v", out.HTFTrend.Weekly)
	}
	if out.Meta.BarsUsed != 6 || out.Meta.DefinitionVersion != "ft-structure-v2" || out.Meta.FirstBarTime == nil ||
		!out.Meta.FirstBarTime.Equal(mainStart) || out.Meta.LastBarTime == nil || !out.Meta.LastBarTime.Equal(mainStart.Add(5*time.Hour)) {
		t.Errorf("meta = %+v", out.Meta)
	}
	raw := string(tr.StructuredContent)
	for _, want := range []string{`"price":"10.50"`, `"order_blocks":{"bullish":[],"bearish":[]}`, `"gaps":{"bullish":[],"bearish":[]}`, `"fakeouts":[{`} {
		if !strings.Contains(raw, want) {
			t.Errorf("response missing %s: %s", want, raw)
		}
	}
	if strings.Contains(raw, `"fakeouts":null`) || strings.Contains(raw, `"resistance":null`) {
		t.Errorf("empty arrays were encoded as null: %s", raw)
	}
}

func TestChartStructureUntilRefusals(t *testing.T) {
	nowFunc = func() time.Time { return structStart.Add(20 * 24 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	s := predServer(t, Options{Predictions: &memStore{}, Klines: &structureKlines{rows: map[string][]binancepublic.Kline{}}})
	for name, tc := range map[string]struct {
		args map[string]any
		want string
	}{
		"unsupported symbol": {
			map[string]any{"symbol": "BYBIT:BTCUSDT", "tf": "1h", "cutoff": structStart.Format(time.RFC3339)},
			codeUnsupportedSymbol,
		},
		"malformed symbol": {
			map[string]any{"symbol": "BTCUSDT", "tf": "1h", "cutoff": structStart.Format(time.RFC3339)},
			codeUnsupportedSymbol,
		},
		"future cutoff": {
			map[string]any{"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": structStart.Add(21 * 24 * time.Hour).Format(time.RFC3339)},
			codeInvalidArgument,
		},
		"bad cutoff": {
			map[string]any{"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": "yesterday"},
			codeInvalidArgument,
		},
	} {
		tr := s.call(t, "chart_structure_until", tc.args)
		if !tr.IsError || !strings.HasPrefix(tr.text(), tc.want+" · ") {
			t.Errorf("%s: isError=%v text=%q, want prefix %s", name, tr.IsError, tr.text(), tc.want)
		}
	}
}

func TestChartStructureUntilToolSchema(t *testing.T) {
	s := predServer(t, Options{Retro: &fakeRetro{}, Predictions: &memStore{}})
	result, rpcErr := s.rpc(t, "tools/list", map[string]any{})
	if rpcErr != nil {
		t.Fatalf("tools/list rpc error: %s", rpcErr)
	}
	var list struct {
		Tools []struct {
			Name        string             `json:"name"`
			Description string             `json:"description"`
			InputSchema *jsonschema.Schema `json:"inputSchema"`
			Annotations struct {
				ReadOnlyHint bool `json:"readOnlyHint"`
			} `json:"annotations"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(result, &list); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, tl := range list.Tools {
		if tl.Name != "chart_structure_until" {
			continue
		}
		found = true
		if !tl.Annotations.ReadOnlyHint {
			t.Error("chart_structure_until is not read-only")
		}
		if tl.Description == "" {
			t.Error("chart_structure_until has no description")
		}
		sc := tl.InputSchema
		if sc == nil || sc.Type != "object" {
			t.Fatalf("schema = %+v", sc)
		}
		for _, name := range []string{"symbol", "tf", "cutoff"} {
			if sc.Properties[name] == nil {
				t.Errorf("missing property %s", name)
			}
			var required bool
			for _, r := range sc.Required {
				required = required || r == name
			}
			if !required {
				t.Errorf("%s is not required", name)
			}
		}
		tf := sc.Properties["tf"]
		if tf == nil || len(tf.Enum) != 4 || tf.Enum[0] != "15m" || tf.Enum[3] != "1d" {
			t.Errorf("tf schema = %+v", tf)
		}
		pivot := sc.Properties["pivot_len"]
		if pivot == nil || pivot.Minimum == nil || *pivot.Minimum != 1 || pivot.Maximum == nil || *pivot.Maximum != 10 || string(pivot.Default) != "2" {
			t.Errorf("pivot_len schema = %+v", pivot)
		}
		levels := sc.Properties["max_levels"]
		if levels == nil || levels.Minimum == nil || *levels.Minimum != 1 || levels.Maximum == nil || *levels.Maximum != 5 || string(levels.Default) != "5" {
			t.Errorf("max_levels schema = %+v", levels)
		}
		if sc.AdditionalProperties == nil || sc.AdditionalProperties.Not == nil {
			t.Errorf("schema accepts unknown fields: %+v", sc.AdditionalProperties)
		}
	}
	if !found {
		t.Fatal("chart_structure_until is not listed with a prediction store")
	}
	for name, args := range map[string]map[string]any{
		"pivot_len too high":  {"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": structStart.Format(time.RFC3339), "pivot_len": 11},
		"max_levels too high": {"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": structStart.Format(time.RFC3339), "max_levels": 6},
		"unknown field":       {"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": structStart.Format(time.RFC3339), "extra": true},
	} {
		res, err := s.rpc(t, "tools/call", map[string]any{"name": "chart_structure_until", "arguments": args})
		if err == nil {
			var tr toolResult
			_ = json.Unmarshal(res, &tr)
			if !tr.IsError {
				t.Errorf("%s was accepted", name)
			}
		}
	}
}

func TestChartStructureUntilNeverLooksAhead(t *testing.T) {
	nowFunc = func() time.Time { return structStart.Add(20 * 24 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })

	baseRows := [][4]string{
		barRow("2", "5", "1.5", "4"),
		barRow("2", "6", "2", "4"),
		barRow("3", "10", "2", "8"),
		barRow("1", "7", "0.5", "6"),
		barRow("3", "8", "2.5", "7"),
		barRow("4", "20", "3", "15"),
		barRow("2", "4", "1", "3"),
		barRow("4", "6", "2", "3.5"),
	}
	// The open is at the previous close, as ob-v1 asks of an engulfing bar.
	future := barRow("3.5", "50", "4.5", "5")
	cutoff := structStart.Add(8 * 24 * time.Hour)

	base := mustStructureBars(t, structStart, 24*time.Hour, baseRows...)
	withFuture := mustStructureBars(t, structStart, 24*time.Hour, append(append([][4]string{}, baseRows...), future)...)
	baseLevels, baseFakeouts := computeLevelsAndFakeouts(testDaily, base, 2, 5)
	allLevels, allFakeouts := computeLevelsAndFakeouts(testDaily, withFuture, 2, 5)
	if len(allLevels.Support) == len(baseLevels.Support) {
		t.Fatal("counterfactual future bar did not change support levels")
	}
	if len(allFakeouts) == len(baseFakeouts) {
		t.Fatal("counterfactual future bar did not change fakeouts")
	}
	if len(testBlocks(testDaily, withFuture).Bullish) == len(testBlocks(testDaily, base).Bullish) {
		t.Fatal("counterfactual future bar did not change order blocks")
	}
	if len(testGaps(testDaily, withFuture).Bullish) == len(testGaps(testDaily, base).Bullish) {
		t.Fatal("counterfactual future bar did not change gaps")
	}
	if htfTrendLabel(testDaily, base, 2) == htfTrendLabel(testDaily, withFuture, 2) {
		t.Fatal("counterfactual future bar did not change daily htf trend")
	}

	run := func(rows [][4]string) structureUntilOut {
		t.Helper()
		fake := &structureKlines{ignoreCutoff: true, rows: map[string][]binancepublic.Kline{
			"1d": klinesOf(structStart, 24*time.Hour, rows...),
		}}
		s := predServer(t, Options{Predictions: &memStore{}, Klines: fake})
		tr := s.call(t, "chart_structure_until", map[string]any{
			"symbol": "BINANCE:BTCUSDT", "tf": "1d", "cutoff": cutoff.Format(time.RFC3339),
		})
		if tr.IsError {
			t.Fatalf("tool error: %s", tr.text())
		}
		var out structureUntilOut
		if err := json.Unmarshal(tr.StructuredContent, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	baseOut := run(baseRows)
	futureOut := run(append(append([][4]string{}, baseRows...), future))
	b, _ := json.Marshal(baseOut)
	f, _ := json.Marshal(futureOut)
	if string(b) != string(f) {
		t.Fatalf("future bar changed the output:\n%s\n%s", b, f)
	}
	if baseOut.Meta.BarsUsed != 8 || baseOut.Meta.LastBarTime == nil || !baseOut.Meta.LastBarTime.Equal(structStart.Add(7*24*time.Hour)) {
		t.Errorf("meta = %+v", baseOut.Meta)
	}
	if len(baseOut.Levels.Support) != 1 || baseOut.Levels.Support[0].Price != "0.5" {
		t.Errorf("support levels = %+v", baseOut.Levels.Support)
	}
	if baseOut.HTFTrend.Daily.Trend != "range" || baseOut.HTFTrend.Daily.CloseAt == nil || !baseOut.HTFTrend.Daily.CloseAt.Equal(cutoff) {
		t.Errorf("daily trend = %+v", baseOut.HTFTrend.Daily)
	}
}
