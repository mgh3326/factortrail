package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// memPlans is an in-memory TradePlanStore. It applies Validate, stamps
// created_at and computes record_mode the way the database does.
type memPlans struct {
	rows    []predictions.PlanRow
	inserts []predictions.TradePlan
	filters []predictions.PlanFilter
	now     time.Time
}

func (m *memPlans) InsertPlan(_ context.Context, p predictions.TradePlan) (predictions.PlanRow, error) {
	m.inserts = append(m.inserts, p)
	if err := p.Validate(); err != nil {
		return predictions.PlanRow{}, err
	}
	mode := predictions.RecordRetro
	if !m.now.After(p.PublishedAt.Add(predictions.LiveWindow)) {
		mode = predictions.RecordLive
	}
	row := predictions.PlanRow{
		ID: int64(len(m.rows) + 1), CreatedAt: m.now, AuthorKind: p.AuthorKind, Author: p.Author, Symbol: p.Symbol, TF: p.TF, Side: p.Side,
		PublishedAt: p.PublishedAt, EntryLow: p.EntryLow, EntryHigh: p.EntryHigh, EntryRule: p.EntryRule, Stop: p.Stop, Targets: p.Targets,
		Partial: p.Partial, ExpiresAt: p.ExpiresAt, Ladder: p.Ladder, Context: p.Context, RecordMode: mode,
	}
	m.rows = append(m.rows, row)
	return row, nil
}

func (m *memPlans) ListPlans(_ context.Context, f predictions.PlanFilter) ([]predictions.PlanRow, error) {
	m.filters = append(m.filters, f)
	return m.rows, nil
}

var planOpen = time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)

func planArgs() map[string]any {
	return map[string]any{
		"author_kind": "analyst", "author": "쉽알남", "symbol": "BINANCE:BTCUSDT", "tf": "1h", "side": "long",
		"published_at": planOpen.Format(time.RFC3339), "entry_low": "100", "entry_high": "110.50", "entry_rule": "touch",
		"stop": "90", "targets": []string{"120", "130"}, "partial": "half_at_t1_then_stop_to_entry",
		"expires_at": planOpen.Add(24 * time.Hour).Format(time.RFC3339), "source_ref": "https://example.test/post/1",
	}
}

// planKlines are 21 closed bars before planOpen (volume 100, the last 150)
// and two after it that fill the plan and reach its first target.
func planKlines() fixedKlines {
	var bars []binancepublic.Kline
	for i := 21; i >= 1; i-- {
		open := planOpen.Add(-time.Duration(i) * time.Hour)
		vol := "100"
		if i == 1 {
			vol = "150"
		}
		bars = append(bars, binancepublic.Kline{Open: open, Close: open.Add(time.Hour), O: "105", H: "106", L: "104", C: "105", BaseVolume: vol})
	}
	bars = append(bars,
		binancepublic.Kline{Open: planOpen, Close: planOpen.Add(time.Hour), O: "111", H: "112", L: "108", C: "111", BaseVolume: "1"},
		binancepublic.Kline{Open: planOpen.Add(time.Hour), Close: planOpen.Add(2 * time.Hour), O: "112", H: "121", L: "111", C: "120", BaseVolume: "1"},
	)
	return fixedKlines{bars: bars}
}

func TestTradePlanToolsAreListedOnlyWithAStore(t *testing.T) {
	without := toolNamesOf(t, predServer(t, Options{Retro: &fakeRetro{}, Predictions: &memStore{}}))
	with := toolNamesOf(t, predServer(t, Options{Retro: &fakeRetro{}, Predictions: &memStore{}, TradePlans: &memPlans{}}))
	have := map[string]bool{}
	for _, n := range with {
		have[n] = true
	}
	for _, n := range []string{"trade_plan_record", "trade_plan_list", "trade_plan_scores"} {
		if !have[n] {
			t.Errorf("tool %s is not listed with a trade plan store (got %v)", n, with)
		}
	}
	if len(with) != len(without)+3 {
		t.Errorf("tools with store = %d, without = %d; want exactly three more", len(with), len(without))
	}
	for _, n := range without {
		if strings.HasPrefix(n, "trade_plan") {
			t.Errorf("tool %s is listed without a trade plan store", n)
		}
	}
}

func TestPlanRecordRetroIncompleteStoresUnavailableVolume(t *testing.T) {
	published := time.Now().UTC().Truncate(time.Second).Add(-(predictions.LiveWindow + time.Minute))
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		result := page()
		result["unknowns"] = []any{map[string]any{"field": "data", "reason": "incomplete_evidence"}}
		return result
	}}
	store := &memPlans{now: published.Add(time.Hour)}
	s := predServer(t, Options{Retro: retro, TradePlans: store})
	args := planArgs()
	args["symbol"], args["tf"] = "UPBIT:BTCKRW", "1h"
	args["published_at"] = published.Format(time.RFC3339)
	args["expires_at"] = published.Add(2 * time.Hour).Format(time.RFC3339)
	tr := s.call(t, "trade_plan_record", args)
	if tr.IsError || len(store.inserts) != 1 {
		t.Fatalf("retro incomplete: isError=%v text=%q inserts=%d", tr.IsError, tr.text(), len(store.inserts))
	}
	var snap struct {
		Volume struct {
			Unavailable string `json:"unavailable"`
		} `json:"volume"`
	}
	if err := json.Unmarshal(store.inserts[0].Context, &snap); err != nil || snap.Volume.Unavailable == "" {
		t.Errorf("volume part = %s (%v), want unavailable", store.inserts[0].Context, err)
	}
}

func TestPlanRecordUpbitConfirmedNoTradeDayDoesNotBlockLivePlan(t *testing.T) {
	published := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Minute)
	last := published.Add(-24 * time.Hour).Truncate(24 * time.Hour)
	var rows []map[string]any
	for i := 0; i < 21; i++ {
		if i == 10 {
			continue // confirmed no_trade day: no candle row in the 21 required opens
		}
		rows = append(rows, upbitRow(last.Add(-time.Duration(20-i)*24*time.Hour), "1", false))
	}
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		result := page(rows...)
		result["unknowns"] = []any{map[string]any{"field": "data", "reason": "incomplete_evidence"}}
		return result
	}}
	store := &memPlans{now: published}
	s := predServer(t, Options{Retro: retro, TradePlans: store})
	args := planArgs()
	args["symbol"], args["tf"] = "UPBIT:BTCKRW", "1d"
	args["published_at"] = published.Format(time.RFC3339)
	args["expires_at"] = published.Add(48 * time.Hour).Format(time.RFC3339)
	tr := s.call(t, "trade_plan_record", args)
	if tr.IsError || len(store.inserts) != 1 {
		t.Fatalf("live incomplete padded read: isError=%v text=%q inserts=%d", tr.IsError, tr.text(), len(store.inserts))
	}
	var snap struct {
		Volume struct {
			Unavailable string `json:"unavailable"`
		} `json:"volume"`
	}
	if err := json.Unmarshal(store.inserts[0].Context, &snap); err != nil || snap.Volume.Unavailable == "" {
		t.Errorf("volume part = %s (%v), want unavailable", store.inserts[0].Context, err)
	}
}

func TestPlanRecordStoresTheServerContextSnapshotAndTheDatabaseModeComesBack(t *testing.T) {
	store := &memPlans{now: planOpen.Add(2 * time.Minute)}
	s := predServer(t, Options{TradePlans: store, Klines: planKlines()})
	tr := s.call(t, "trade_plan_record", planArgs())
	if tr.IsError {
		t.Fatalf("error: %s", tr.text())
	}
	var row map[string]any
	if err := json.Unmarshal(tr.StructuredContent, &row); err != nil {
		t.Fatal(err)
	}
	if row["record_mode"] != "live" || row["entry_high"] != "110.50" {
		t.Errorf("row = record_mode %v entry_high %v, want live and the decimal text kept", row["record_mode"], row["entry_high"])
	}
	in := store.inserts[0]
	var snap struct {
		Version int `json:"version"`
		Volume  struct {
			Value  map[string]string `json:"value"`
			Source string            `json:"source"`
		} `json:"volume"`
		FundingRate struct {
			Unavailable string `json:"unavailable"`
		} `json:"funding_rate"`
		MarketTemperature struct {
			Unavailable string `json:"unavailable"`
		} `json:"market_temperature"`
	}
	if err := json.Unmarshal(in.Context, &snap); err != nil {
		t.Fatalf("context %s: %v", in.Context, err)
	}
	if snap.Volume.Value["ratio"] != "1.500000" || snap.Volume.Source != "binance_public" {
		t.Errorf("volume = %+v, want ratio 1.5 from the public klines", snap.Volume)
	}
	if snap.FundingRate.Unavailable != "api_missing" || snap.MarketTemperature.Unavailable == "" {
		t.Errorf("funding %q temperature %q, want the unavailable reasons, not zero", snap.FundingRate.Unavailable, snap.MarketTemperature.Unavailable)
	}
	// recorded two hours after publication: retro
	store.now = planOpen.Add(2 * time.Hour)
	tr = s.call(t, "trade_plan_record", planArgs())
	var late map[string]any
	_ = json.Unmarshal(tr.StructuredContent, &late)
	if late["record_mode"] != "retro" {
		t.Errorf("late record_mode = %v, want retro", late["record_mode"])
	}
}

// stuckKlines answers only when its context ends, or after a long wait.
type stuckKlines struct{}

func (stuckKlines) ClosedUntil(ctx context.Context, _, _ string, _ time.Time, _ int) ([]binancepublic.Kline, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(4 * time.Second):
		return nil, errors.New("slow source")
	}
}

func TestPlanRecordedInsideTheLiveWindowStopsTheSnapshotBuildBeforeTheWindowCloses(t *testing.T) {
	old := liveReserve
	liveReserve = predictions.LiveWindow - time.Second // the build may run one second past published_at
	defer func() { liveReserve = old }()
	published := time.Now().UTC().Truncate(time.Second)
	args := planArgs()
	args["published_at"] = published.Format(time.RFC3339)
	args["expires_at"] = published.Add(24 * time.Hour).Format(time.RFC3339)
	store := &memPlans{now: published}
	s := predServer(t, Options{TradePlans: store, Klines: stuckKlines{}})
	start := time.Now()
	tr := s.call(t, "trade_plan_record", args)
	if tr.IsError {
		t.Fatalf("error: %s", tr.text())
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("record took %s, want the build cut at its live-window deadline", took)
	}
	var snap struct {
		Volume struct {
			Unavailable string `json:"unavailable"`
		} `json:"volume"`
	}
	if len(store.inserts) != 1 || json.Unmarshal(store.inserts[0].Context, &snap) != nil || snap.Volume.Unavailable == "" {
		t.Errorf("inserts = %d, want one plan with unavailable volume", len(store.inserts))
	}
}

func TestPlanRecordBINANCEKlinesUnavailableStoresUnavailableVolume(t *testing.T) {
	store := &memPlans{now: planOpen.Add(time.Minute)}
	s := predServer(t, Options{TradePlans: store, Klines: failingKlines{}})
	tr := s.call(t, "trade_plan_record", planArgs())
	if tr.IsError || len(store.inserts) != 1 {
		t.Fatalf("error: %s inserts=%d", tr.text(), len(store.inserts))
	}
	var snap struct {
		Volume struct {
			Unavailable string `json:"unavailable"`
		} `json:"volume"`
	}
	if err := json.Unmarshal(store.inserts[0].Context, &snap); err != nil || snap.Volume.Unavailable == "" {
		t.Errorf("volume part = %s (%v), want unavailable", store.inserts[0].Context, err)
	}
}

func TestPlanIncompleteEvidenceWithExpiredBuildDeadlineStoresUnavailableVolume(t *testing.T) {
	published := time.Now().UTC().Truncate(time.Second).Add(-(predictions.LiveWindow - 4*time.Second))
	open := published.Truncate(24 * time.Hour).Add(-24 * time.Hour)
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		result := page(upbitRow(open, "1", false))
		result["unknowns"] = []any{map[string]any{"field": "data", "reason": "incomplete_evidence"}}
		return result
	}}
	store := &memPlans{now: published}
	s := predServer(t, Options{Retro: retro, TradePlans: store})
	args := planArgs()
	args["symbol"], args["tf"] = "UPBIT:BTCKRW", "1d"
	args["published_at"] = published.Format(time.RFC3339)
	args["expires_at"] = published.Add(48 * time.Hour).Format(time.RFC3339)
	tr := s.call(t, "trade_plan_record", args)
	if tr.IsError || len(store.inserts) != 1 {
		t.Fatalf("error: %s inserts=%d", tr.text(), len(store.inserts))
	}
	var snap struct {
		Volume struct {
			Unavailable string `json:"unavailable"`
		} `json:"volume"`
	}
	if err := json.Unmarshal(store.inserts[0].Context, &snap); err != nil || snap.Volume.Unavailable == "" {
		t.Errorf("volume part = %s (%v), want unavailable", store.inserts[0].Context, err)
	}
}

func TestPlanRecordRefusalsUseClosedCodesAndWriteNothing(t *testing.T) {
	store := &memPlans{now: planOpen}
	s := predServer(t, Options{TradePlans: store, Klines: planKlines()})
	for name, tc := range map[string]struct {
		mutate func(map[string]any)
		want   string
	}{
		"unsupported symbol":   {func(a map[string]any) { a["symbol"] = "KRX:00593" }, codeUnsupportedSymbol},
		"bad published_at":     {func(a map[string]any) { a["published_at"] = "tomorrow" }, codeInvalidArgument},
		"stop above a long":    {func(a map[string]any) { a["stop"] = "105" }, codeInvalidArgument},
		"targets not rising":   {func(a map[string]any) { a["targets"] = []string{"130", "120"} }, codeInvalidArgument},
		"first target in zone": {func(a map[string]any) { a["targets"] = []string{"110"} }, codeInvalidArgument},
		"expiry before":        {func(a map[string]any) { a["expires_at"] = planOpen.Add(-time.Hour).Format(time.RFC3339) }, codeInvalidArgument},
		"unknown field":        {func(a map[string]any) { a["record_mode"] = "live" }, ""},
		"ladder weights not one": {func(a map[string]any) {
			a["ladder"] = []map[string]string{{"price": "110", "weight": "0.5"}, {"price": "105", "weight": "0.4"}}
		}, codeInvalidArgument},
		"ladder price above the zone": {func(a map[string]any) {
			a["ladder"] = []map[string]string{{"price": "111", "weight": "0.5"}, {"price": "105", "weight": "0.5"}}
		}, codeInvalidArgument},
		"ladder with close_back": {func(a map[string]any) {
			a["entry_rule"] = "close_back"
			a["ladder"] = []map[string]string{{"price": "110", "weight": "1"}}
		}, codeInvalidArgument},
		"ladder level with a stray field": {func(a map[string]any) {
			a["ladder"] = []map[string]string{{"price": "110", "weight": "1", "note": "x"}}
		}, ""},
	} {
		a := planArgs()
		tc.mutate(a)
		tr := s.call(t, "trade_plan_record", a)
		if !tr.IsError || (tc.want != "" && !strings.HasPrefix(tr.text(), tc.want+" · ")) {
			t.Errorf("%s: isError=%v text=%q, want %s", name, tr.IsError, tr.text(), tc.want)
		}
	}
	if len(store.inserts) != 0 {
		t.Errorf("%d plans reached the store, want none", len(store.inserts))
	}
}

func TestPlanListPassesFiltersThrough(t *testing.T) {
	store := &memPlans{now: planOpen}
	s := predServer(t, Options{TradePlans: store, Klines: planKlines()})
	tr := s.call(t, "trade_plan_list", map[string]any{"author_kind": "analyst", "record_mode": "retro", "symbol": "BINANCE:BTCUSDT", "limit": 5})
	if tr.IsError {
		t.Fatal(tr.text())
	}
	f := store.filters[0]
	if f.AuthorKind != "analyst" || f.RecordMode != "retro" || f.Symbol != "BINANCE:BTCUSDT" || f.Limit != 5 {
		t.Errorf("filter = %+v", f)
	}
	if bad := s.call(t, "trade_plan_list", map[string]any{"record_mode": "blind"}); !bad.IsError {
		t.Error("record_mode blind was accepted")
	}
}

func TestPlanScoresReplayStoredPlansAndSplitThemByContextBucket(t *testing.T) {
	nowFunc = func() time.Time { return planOpen.Add(2*time.Hour + time.Minute) }
	t.Cleanup(func() { nowFunc = time.Now })
	store := &memPlans{now: planOpen.Add(time.Minute)}
	s := predServer(t, Options{TradePlans: store, Klines: planKlines()})
	if tr := s.call(t, "trade_plan_record", planArgs()); tr.IsError {
		t.Fatal(tr.text())
	}
	tr := s.call(t, "trade_plan_scores", map[string]any{})
	if tr.IsError {
		t.Fatal(tr.text())
	}
	var out struct {
		Count int `json:"count"`
		Plans []struct {
			State      string            `json:"state"`
			Reason     string            `json:"reason"`
			TargetsHit int               `json:"targets_hit"`
			Entry      *string           `json:"entry_price"`
			Buckets    map[string]string `json:"context_buckets"`
		} `json:"plans"`
		Aggregates []struct {
			RecordMode string `json:"record_mode"`
			Plans      int    `json:"plans"`
			Entered    int    `json:"entered"`
			Open       int    `json:"open"`
		} `json:"aggregates"`
		Context []struct {
			Dimension string `json:"dimension"`
			Bucket    string `json:"bucket"`
			Plans     int    `json:"plans"`
		} `json:"context_aggregates"`
	}
	if err := json.Unmarshal(tr.StructuredContent, &out); err != nil {
		t.Fatal(err)
	}
	if out.Count != 1 || out.Plans[0].State != "open" || out.Plans[0].TargetsHit != 1 || out.Plans[0].Entry == nil || *out.Plans[0].Entry != "110.50" {
		t.Errorf("plans = %+v, want open after t1 with the fill at 110.50", out.Plans)
	}
	if out.Plans[0].Buckets["volume"] != "above_avg" || out.Plans[0].Buckets["funding"] != "na" {
		t.Errorf("buckets = %v", out.Plans[0].Buckets)
	}
	if len(out.Aggregates) != 1 || out.Aggregates[0].RecordMode != "live" || out.Aggregates[0].Open != 1 {
		t.Errorf("aggregates = %+v", out.Aggregates)
	}
	found := false
	for _, c := range out.Context {
		if c.Dimension == "volume" && c.Bucket == "above_avg" && c.Plans == 1 {
			found = true
		}
	}
	if !found {
		t.Errorf("context aggregates = %+v, want volume above_avg with the plan", out.Context)
	}
	// no bar reader at all: the plan is unknown, never a loss
	s = predServer(t, Options{TradePlans: store})
	tr = s.call(t, "trade_plan_scores", map[string]any{})
	if tr.IsError || !strings.Contains(string(tr.StructuredContent), `"state":"unknown"`) {
		t.Errorf("without a reader: %s", tr.StructuredContent)
	}
}

// Inside the last liveReserve of the window the build is cut at once, not left unbounded.
func TestPlanRecordedInTheLastSecondsOfTheLiveWindowIsNotLeftToASlowFetch(t *testing.T) {
	published := time.Now().UTC().Truncate(time.Second).Add(-(predictions.LiveWindow - 4*time.Second)) // 4s left, reserve is 10s
	args := planArgs()
	args["published_at"] = published.Format(time.RFC3339)
	args["expires_at"] = published.Add(24 * time.Hour).Format(time.RFC3339)
	store := &memPlans{now: published}
	s := predServer(t, Options{TradePlans: store, Klines: stuckKlines{}})
	start := time.Now()
	tr := s.call(t, "trade_plan_record", args)
	if tr.IsError {
		t.Fatalf("error: %s", tr.text())
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("record took %s, want an immediate cut", took)
	}
	var snap struct {
		Volume struct {
			Unavailable string `json:"unavailable"`
		} `json:"volume"`
	}
	if len(store.inserts) != 1 || json.Unmarshal(store.inserts[0].Context, &snap) != nil || snap.Volume.Unavailable == "" {
		t.Errorf("inserts = %d, want one plan with unavailable volume", len(store.inserts))
	}
}

// The ladder goes in through trade_plan_record, comes back from trade_plan_list
// and trade_plan_scores shows each level's fill and the filled weight.
func TestPlanLadderRecordListAndScores(t *testing.T) {
	nowFunc = func() time.Time { return planOpen.Add(2*time.Hour + time.Minute) }
	t.Cleanup(func() { nowFunc = time.Now })
	store := &memPlans{now: planOpen.Add(time.Minute)}
	s := predServer(t, Options{TradePlans: store, Klines: planKlines()})
	a := planArgs()
	a["ladder"] = []map[string]string{{"price": "110.50", "weight": "0.25"}, {"price": "105", "weight": "0.25"}, {"price": "100", "weight": "0.5"}}
	if tr := s.call(t, "trade_plan_record", a); tr.IsError {
		t.Fatal(tr.text())
	}
	if got := store.inserts[0].Ladder; len(got) != 3 || got[0] != (predictions.LadderLevel{Price: "110.50", Weight: "0.25"}) {
		t.Fatalf("ladder reaching the store = %+v", got)
	}
	type ladderOut struct {
		Price  string `json:"price"`
		Weight string `json:"weight"`
	}
	tr := s.call(t, "trade_plan_list", map[string]any{})
	var list struct {
		Plans []struct {
			Ladder []ladderOut `json:"ladder"`
		} `json:"plans"`
	}
	if err := json.Unmarshal(tr.StructuredContent, &list); err != nil || len(list.Plans) != 1 || len(list.Plans[0].Ladder) != 3 || list.Plans[0].Ladder[2] != (ladderOut{"100", "0.5"}) {
		t.Fatalf("list = %s (%v)", tr.StructuredContent, err)
	}
	tr = s.call(t, "trade_plan_scores", map[string]any{})
	var out struct {
		Plans []struct {
			State        string  `json:"state"`
			Entry        *string `json:"entry_price"`
			FilledWeight *string `json:"filled_weight"`
			Fills        []struct {
				Price  string  `json:"price"`
				Filled bool    `json:"filled"`
				At     *string `json:"fill_bar_open_at"`
			} `json:"ladder_fills"`
		} `json:"plans"`
	}
	if err := json.Unmarshal(tr.StructuredContent, &out); err != nil || len(out.Plans) != 1 {
		t.Fatalf("scores = %s (%v)", tr.StructuredContent, err)
	}
	pl := out.Plans[0]
	// bar 1 trades down to 108: the top level (110.50) fills, 105 and 100 do not
	if pl.State != "open" || pl.FilledWeight == nil || *pl.FilledWeight != "0.25000000" || pl.Entry == nil || *pl.Entry != "110.50000000" {
		t.Errorf("plan = %+v", pl)
	}
	if len(pl.Fills) != 3 || !pl.Fills[0].Filled || pl.Fills[0].At == nil || pl.Fills[1].Filled || pl.Fills[2].Filled || pl.Fills[2].At != nil {
		t.Errorf("fills = %+v", pl.Fills)
	}
	// a plan without a ladder carries neither field
	store.rows[0].Ladder = nil
	tr = s.call(t, "trade_plan_scores", map[string]any{})
	if strings.Contains(string(tr.StructuredContent), "ladder_fills") || strings.Contains(string(tr.StructuredContent), "filled_weight") {
		t.Errorf("non-ladder scores carry ladder fields: %s", tr.StructuredContent)
	}
}

func TestStockPlanRecordListAndScores(t *testing.T) {
	day := time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return day.Add(22 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	store := &memPlans{now: day}
	stored := storedChartFunc(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		if q.AsOf.Before(day) {
			return chartseries.Result{}, errors.New("context unavailable")
		}
		venue := map[string]string{"005930": "KRX", "MSFT": "NASD", "BRK.B": "NYSE", "SPY": "AMEX"}[q.Symbol]
		return chartseries.Result{Bars: chartseries.Daily(q, []chartseries.Row{{At: day, Venue: venue, Open: "112", Low: "108", High: "115", Close: "112", Volume: "10"}})}, nil
	})
	s := predServer(t, Options{TradePlans: store, StoredChart: stored})
	for _, symbol := range []string{"KRX:005930", "NASDAQ:MSFT", "NYSE:BRK.B", "AMEX:SPY"} {
		args := planArgs()
		args["symbol"], args["tf"] = symbol, "1d"
		args["published_at"], args["expires_at"] = "2025-12-01T08:00:00+09:00", "2025-12-01T15:30:00+09:00"
		if symbol != "KRX:005930" {
			args["expires_at"] = "2025-12-01T21:00:00Z"
		}
		if tr := s.call(t, "trade_plan_record", args); tr.IsError {
			t.Fatalf("%s: %s", symbol, tr.text())
		}
		if got := store.inserts[len(store.inserts)-1]; got.Symbol != symbol || !strings.Contains(string(got.Context), "bars_unavailable") {
			t.Fatalf("stored %+v context %s", got, got.Context)
		}
		if tr := s.call(t, "trade_plan_list", map[string]any{"symbol": symbol}); tr.IsError || store.filters[len(store.filters)-1].Symbol != symbol {
			t.Fatal(tr.text())
		}
	}
	tr := s.call(t, "trade_plan_scores", map[string]any{})
	var out tradePlanScoresOut
	if tr.IsError || json.Unmarshal(tr.StructuredContent, &out) != nil || len(out.Plans) != 4 {
		t.Fatal(tr.text())
	}
	for _, row := range out.Plans {
		if row.State != "expired_open" || row.EntryBarOpen == nil || !row.EntryBarOpen.Equal(day) {
			t.Errorf("score %+v", row)
		}
	}
}

func TestStockPlanRecordBounds(t *testing.T) {
	store := &memPlans{}
	s := predServer(t, Options{TradePlans: store})
	for _, tc := range []struct{ tf, start, end, want string }{
		{"4h", "2025-12-01T08:00:00+09:00", "2025-12-01T15:30:00+09:00", "1d"},
		{"1d", "2025-12-01T09:05:00+09:00", "2025-12-01T15:30:00+09:00", "at least 1"},
		{"1d", "2025-11-29T00:00:00Z", "2025-11-30T23:00:00Z", "at least 1"},
		{"1d", "2025-12-25T00:00:00Z", "2025-12-25T12:00:00Z", "at least 1"},
	} {
		args := planArgs()
		args["symbol"], args["tf"], args["published_at"], args["expires_at"] = "KRX:005930", tc.tf, tc.start, tc.end
		tr := s.call(t, "trade_plan_record", args)
		if !tr.IsError || !strings.HasPrefix(tr.text(), codeInvalidArgument) || !strings.Contains(tr.text(), tc.want) {
			t.Errorf("%+v: %s", tc, tr.text())
		}
	}
	if len(store.inserts) != 0 {
		t.Fatal("invalid plan reached store")
	}
}

func TestStockPlanSessionLimit(t *testing.T) {
	store := &memPlans{}
	s := predServer(t, Options{TradePlans: store})
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start
	args := planArgs()
	args["symbol"], args["tf"], args["published_at"] = "KRX:005930", "1d", start.Format(time.RFC3339)
	for n := 1; n <= 261; n++ {
		end = chartseries.DailyEndAfter("kr", end)
		if n < 260 {
			continue
		}
		_, closeAt, _ := chartseries.StockDay("kr", end)
		args["expires_at"] = closeAt.Format(time.RFC3339)
		tr := s.call(t, "trade_plan_record", args)
		if n == 260 && tr.IsError {
			t.Fatal(tr.text())
		}
		if n == 261 && (!tr.IsError || !strings.HasPrefix(tr.text(), codeInvalidArgument) || !strings.Contains(tr.text(), "at most 260")) {
			t.Fatal(tr.text())
		}
	}
	if len(store.inserts) != 1 {
		t.Fatalf("inserts: %d", len(store.inserts))
	}
}
