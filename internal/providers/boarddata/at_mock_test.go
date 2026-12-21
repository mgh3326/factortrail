package boarddata

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func strptr(s string) *string { return &s }

func timeptr(t time.Time) *time.Time {
	u := t.UTC()
	return &u
}

func meta(t *testing.T, raw string) map[string]any {
	t.Helper()
	m := decodeJSONMap(raw)
	if m == nil {
		t.Fatalf("invalid fixture meta JSON: %s", raw)
	}
	return m
}

func fixtureOrder(id int64) *mockOrder {
	return &mockOrder{
		ID:            id,
		StrategyID:    "SYN_STRATEGY",
		Venue:         "alpaca_paper",
		AccountRef:    "synthetic-account",
		EpisodeID:     "ep",
		Symbol:        "SPY",
		Side:          "buy",
		Qty:           strptr("1"),
		ClientOrderID: "ep",
		Status:        "closed",
	}
}

func equalInt(t *testing.T, got any, want int) {
	t.Helper()
	switch v := got.(type) {
	case int:
		if v != want {
			t.Fatalf("got %v (%T), want %d", got, got, want)
		}
	case int64:
		if v != int64(want) {
			t.Fatalf("got %v (%T), want %d", got, got, want)
		}
	default:
		t.Fatalf("got %v (%T), want %d", got, got, want)
	}
}

func rowByStrategy(t *testing.T, data any, strategy string) map[string]any {
	t.Helper()
	list, ok := data.([]map[string]any)
	if !ok {
		t.Fatalf("data = %T, want []map[string]any", data)
	}
	for _, row := range list {
		if row["strategy_id"] == strategy {
			return row
		}
	}
	t.Fatalf("no row for strategy %s in %v", strategy, list)
	return nil
}

func TestLevelPlanEpisodeUsesMetaPlanAndLegsAndExactPnL(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 14, 30, 0, 0, time.UTC)
	t1 := time.Date(2026, 1, 2, 15, 1, 0, 0, time.UTC)
	entry := fixtureOrder(1)
	entry.StrategyID = "level_plan.level-plan-v2-rule-1"
	entry.Venue = "binance_spot_demo"
	entry.AccountRef = "binance_demo_synthetic"
	entry.EpisodeID = "lp-BTCUSDT-v3-p42"
	entry.Symbol = "BTCUSDT"
	entry.Side = "buy"
	entry.Qty = strptr("1.000000000000000000")
	entry.ClientOrderID = "lpm-e1-synthetic"
	entry.BrokerOrderID = strptr("SYNTH-BROKER-ENTRY-1")
	entry.Status = "filled"
	entry.OpenedAt = timeptr(t0)
	entry.EntryPrice = strptr("100.00")
	entry.Meta = meta(t, `{"executor":"level_plan_mock","plan_id":42,"plan_version":3,"leg":"entry","seq":1,"limit_price":"100","filled_qty":"1.000","net_qty":"0.999","fill_observed_at":"2026-01-02T14:31:00Z"}`)

	exit := fixtureOrder(2)
	exit.StrategyID = entry.StrategyID
	exit.Venue = entry.Venue
	exit.AccountRef = entry.AccountRef
	exit.EpisodeID = entry.EpisodeID
	exit.Symbol = entry.Symbol
	exit.Side = "sell"
	exit.Qty = strptr("0.999000000000000000")
	exit.ClientOrderID = "lpm-t1-synthetic"
	exit.BrokerOrderID = strptr("SYNTH-BROKER-EXIT-2")
	exit.Status = "filled"
	exit.ExitPrice = strptr("110.00")
	exit.Meta = meta(t, `{"executor":"level_plan_mock","plan_id":42,"plan_version":3,"leg":"target","seq":1,"filled_qty":"0.999","net_qty":"0.999","fill_observed_at":"2026-01-02T15:01:00Z"}`)

	snap := &snapshot{orders: []*mockOrder{entry, exit}, ordersOK: true, candidatesOK: true}
	digest := readerParamsDigest("mock_round_trips", map[string]*string{"strategy_id": nil, "venue": nil})
	res := renderRoundTrips(snap, 100, nil, 0, digest, t1)
	row := rowByStrategy(t, res["data"], entry.StrategyID)
	if row["state"] != "closed" || row["reason"] != nil {
		t.Fatalf("state/reason = %v/%v", row["state"], row["reason"])
	}
	if row["entry_price"] != "100" || row["exit_price"] != "110" || row["realized_pnl_amount"] != "9.89" {
		t.Fatalf("prices/pnl = %v %v %v, want 100 110 9.89 (0.999*110 - 1*100)",
			row["entry_price"], row["exit_price"], row["realized_pnl_amount"])
	}
	if row["currency"] != "USDT" || row["unit"] != "currency" || row["basis"] != "inference" || row["mode"] != "mock" {
		t.Fatalf("row envelope = %+v", row)
	}
	if row["fill_time"] != "2026-01-02T15:01:00Z" || row["fill_time_basis"] != "observed_snapshot" {
		t.Fatalf("fill time = %v %v", row["fill_time"], row["fill_time_basis"])
	}
	legs := row["legs"].([]map[string]any)
	if len(legs) != 2 || legs[0]["role"] != "entry" || legs[1]["role"] != "exit" {
		t.Fatalf("legs = %+v", legs)
	}
	if legs[0]["quantity"] != "1" || legs[1]["quantity"] != "0.999" || legs[0]["broker_order_bound"] != true {
		t.Fatalf("leg values = %+v", legs)
	}
	body, _ := json.Marshal(res)
	for _, private := range []string{"SYNTH-BROKER-ENTRY-1", "SYNTH-BROKER-EXIT-2", "lpm-e1-synthetic", "lp-BTCUSDT-v3-p42", "binance_demo_synthetic"} {
		if strings.Contains(string(body), private) {
			t.Fatalf("response leaks private identifier %q: %s", private, body)
		}
	}
}

func TestZoneLadderCandidateAndJournalTradesProduceClosedPnL(t *testing.T) {
	buyTime := int64(1767364260000)  // 2026-01-02T14:31:00Z
	sellTime := int64(1767367860000) // 2026-01-02T15:31:00Z
	buy := fixtureOrder(30)
	buy.StrategyID = zoneStrategy
	buy.Venue = zoneVenue
	buy.AccountRef = "binance_demo_synthetic"
	buy.EpisodeID = "BTCUSDT:ob:1767352800"
	buy.Symbol = "BTCUSDT"
	buy.Side = "buy"
	buy.Qty = strptr("3.000000000000000000")
	buy.ClientOrderID = "zl-buy-synthetic"
	buy.BrokerOrderID = strptr("SYNTH-ZONE-BUY-1")
	buy.Status = "closed"
	buy.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"buy-0","side":"buy","qty":"3","price":"100","tif":"GTC"},"zone_evidence":{"order_id":"SYNTH-ZONE-BUY-1","status":"FILLED","trades":[{"id":"TRADE-1","qty":"3","price":"100","time_ms":1767364260000,"base_fee":"0.003"}]}}`)

	sell := fixtureOrder(31)
	*sell = *fixtureOrder(31)
	sell.StrategyID = zoneStrategy
	sell.Venue = zoneVenue
	sell.AccountRef = buy.AccountRef
	sell.EpisodeID = buy.EpisodeID
	sell.Symbol = buy.Symbol
	sell.Side = "sell"
	sell.Qty = strptr("2.997")
	sell.ClientOrderID = "zl-sell-synthetic"
	sell.BrokerOrderID = strptr("SYNTH-ZONE-SELL-2")
	sell.Status = "closed"
	sell.ClosedAt = timeptr(time.Date(2026, 1, 2, 15, 31, 5, 0, time.UTC))
	sell.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"t1","side":"sell","qty":"2.997","price":"110","tif":"GTC"},"zone_evidence":{"order_id":"SYNTH-ZONE-SELL-2","status":"FILLED","trades":[{"id":"TRADE-2","qty":"2.997","price":"110","time_ms":1767367860000,"base_fee":"0"}]}}`)
	candidate := &zoneCandidate{
		AccountRef:   buy.AccountRef,
		CandidateKey: buy.EpisodeID,
		Symbol:       "BTCUSDT",
		Active:       false,
		Payload:      meta(t, `{"zone":{"symbol":"BTCUSDT","arm":"ob","formed":1767352800,"sign":1,"top":"110","mid":"105","bottom":"100","stop":"95","t1":"110","exclusion":null},"status":"t1_t2","cursor":1767352800,"legs":[{"name":"buy-0","side":"buy","qty":"3","price":"100","tif":"GTC"}],"dust":null,"net_r":"1.234"}`),
	}
	snap := &snapshot{orders: []*mockOrder{buy, sell}, candidates: []*zoneCandidate{candidate}, ordersOK: true, candidatesOK: true, candQueried: true}
	digest := readerParamsDigest("mock_round_trips", map[string]*string{"strategy_id": nil, "venue": nil})
	res := renderRoundTrips(snap, 100, nil, 0, digest, time.Now().UTC())
	row := rowByStrategy(t, res["data"], zoneStrategy)
	if row["state"] != "closed" || row["reason"] != nil {
		t.Fatalf("state/reason = %v/%v", row["state"], row["reason"])
	}
	if row["entry_price"] != "100" || row["exit_price"] != "110" || row["realized_pnl_amount"] != "29.67" {
		t.Fatalf("zone prices/pnl = %v %v %v, want 100 110 29.67", row["entry_price"], row["exit_price"], row["realized_pnl_amount"])
	}
	if row["currency"] != "USDT" || row["opened_at"] != "2026-01-02T14:31:00Z" ||
		row["closed_at"] != "2026-01-02T15:31:05Z" || row["fill_time"] != "2026-01-02T15:31:00Z" {
		t.Fatalf("zone times/currency = %v %v %v %v", row["currency"], row["opened_at"], row["closed_at"], row["fill_time"])
	}
	if row["fill_time_basis"] != "broker_activity_time" {
		t.Fatalf("fill_time_basis = %v", row["fill_time_basis"])
	}
	// The dust price is not involved when remaining inventory is zero, even sentinel values.
	if row["realized_pnl_amount"] != "29.67" {
		t.Fatalf("pnl = %v", row["realized_pnl_amount"])
	}
	_ = buyTime
	_ = sellTime
}

func TestLegacyClosedEpisodeKeepsATSemantics(t *testing.T) {
	opened := time.Date(2026, 1, 2, 14, 30, 0, 0, time.UTC)
	closed := time.Date(2026, 1, 5, 14, 30, 0, 0, time.UTC)
	entry := fixtureOrder(10)
	entry.EpisodeID = "ep-legacy"
	entry.ClientOrderID = "ep-legacy"
	entry.Side = "buy"
	entry.Status = "closed"
	entry.BrokerOrderID = strptr("SYNTH-LEGACY-ENTRY")
	entry.OpenedAt = timeptr(opened)
	entry.ClosedAt = timeptr(closed)
	entry.EntryPrice = strptr("100")
	entry.ExitPrice = strptr("103")
	entry.RealizedPnL = strptr("3")
	exit := fixtureOrder(11)
	exit.EpisodeID = "ep-legacy"
	exit.ClientOrderID = "ep-legacy-x1"
	exit.Side = "sell"
	exit.Status = "closed"
	exit.BrokerOrderID = strptr("SYNTH-LEGACY-EXIT")
	exit.Meta = meta(t, `{"filled_at":"2026-01-05T14:40:00Z","fill_time_basis":"broker_filled_at"}`)
	ep := buildLegacyEpisode([]*mockOrder{entry, exit})
	if ep.State != "closed" || ep.Reason != "" || !ep.Closed || !ep.PnLKnown {
		t.Fatalf("legacy episode = %+v", ep)
	}
	if ep.RealizedPnL == nil || *ep.RealizedPnL != "3" || ep.EntryPrice == nil || *ep.EntryPrice != "100" {
		t.Fatalf("legacy pnl/price = %+v", ep)
	}
	if ep.FillTime == nil || ep.FillTime.Format(time.RFC3339) != "2026-01-05T14:40:00Z" || ep.FillTimeBasis != "broker_filled_at" {
		t.Fatalf("legacy fill time = %v %q", ep.FillTime, ep.FillTimeBasis)
	}
	if len(ep.Legs) != 2 || ep.Legs[0].role != "entry" || ep.Legs[1].role != "exit" {
		t.Fatalf("legacy legs = %+v", ep.Legs)
	}
}

func TestLevelPlanGroupingByPlanIDVersionAndArm(t *testing.T) {
	base := func(id int64, strategy, arm, leg, side, status, price string) *mockOrder {
		o := fixtureOrder(id)
		o.StrategyID = strategy
		o.Venue = "alpaca_paper"
		o.AccountRef = "paper_synthetic"
		o.EpisodeID = "lp-SPY-v5-p77"
		o.Symbol = "SPY"
		o.Side = side
		o.ClientOrderID = strategy + "-" + leg + "-" + arm
		o.Status = status
		if side == "buy" {
			o.EntryPrice = strptr(price)
		} else {
			o.ExitPrice = strptr(price)
		}
		raw, _ := json.Marshal(map[string]any{
			"executor": "level_plan_mock", "plan_id": 77, "plan_version": 5,
			"arm": arm, "leg": leg, "filled_qty": "1", "net_qty": "1",
			"fill_observed_at": "2026-01-02T14:30:00Z",
		})
		o.Meta = decodeJSONMap(string(raw))
		return o
	}
	orders := []*mockOrder{
		base(1, "level_plan.v1.full_score", "full_score", "entry", "buy", "filled", "100"),
		base(2, "level_plan.v1.full_score", "full_score", "target", "sell", "filled", "110"),
		base(3, "level_plan.v1.price_only", "price_only", "entry", "buy", "filled", "100"),
	}
	eps := buildEpisodes(&snapshot{orders: orders, ordersOK: true, candidatesOK: true})
	if len(eps) != 2 {
		t.Fatalf("episodes = %d, want 2 arms", len(eps))
	}
	byStrategy := map[string]episodeView{}
	for _, ep := range eps {
		byStrategy[ep.StrategyID] = ep
	}
	if byStrategy["level_plan.v1.full_score"].State != "closed" {
		t.Fatalf("full_score state = %s", byStrategy["level_plan.v1.full_score"].State)
	}
	if byStrategy["level_plan.v1.price_only"].State != "open" || byStrategy["level_plan.v1.price_only"].Reason != "awaiting_close_evidence" {
		t.Fatalf("price_only state = %s/%s, want open awaiting_close_evidence", byStrategy["level_plan.v1.price_only"].State, byStrategy["level_plan.v1.price_only"].Reason)
	}
}

func TestUnresolvedReasonsOnlyWhenEvidenceIsGenuinelyMissing(t *testing.T) {
	levelRow := func(id int64, leg, side, status, episode string, filled *string, price *string) *mockOrder {
		o := fixtureOrder(id)
		o.StrategyID = "level_plan.v1"
		o.Venue = "binance_spot_demo"
		o.AccountRef = "demo"
		o.EpisodeID = episode
		o.Symbol = "ETHUSDT"
		o.Side = side
		o.ClientOrderID = episode + "-" + leg
		o.Status = status
		if side == "buy" {
			o.EntryPrice = price
		} else {
			o.ExitPrice = price
		}
		metaMap := map[string]any{"executor": "level_plan_mock", "plan_id": 1, "plan_version": 1, "leg": leg}
		if filled != nil {
			metaMap["filled_qty"] = *filled
			metaMap["net_qty"] = *filled
		}
		o.Meta = metaMap
		return o
	}
	sendingEntry := levelRow(1, "entry", "buy", "sending", "sending", nil, nil)
	acceptedEntry := levelRow(2, "entry", "buy", "accepted", "accepted", nil, nil)
	plannedEntry := levelRow(3, "entry", "buy", "planned", "planned", nil, nil)
	rejectedEntry := levelRow(4, "entry", "buy", "rejected", "rejected", strptr("0"), nil)
	missingQty := levelRow(5, "entry", "buy", "filled", "missingqty", nil, strptr("100"))
	missingPriceEntry := levelRow(6, "entry", "buy", "filled", "missingprice", strptr("1"), nil)
	missingPriceExit := levelRow(7, "target", "sell", "filled", "missingprice", strptr("1"), strptr("110"))
	noExit := levelRow(8, "entry", "buy", "filled", "noexit", strptr("1"), strptr("100"))

	zoneMissingEvidence := fixtureOrder(20)
	zoneMissingEvidence.StrategyID = zoneStrategy
	zoneMissingEvidence.Venue = zoneVenue
	zoneMissingEvidence.AccountRef = "demo"
	zoneMissingEvidence.EpisodeID = "ETHUSDT:ob:1"
	zoneMissingEvidence.Side = "buy"
	zoneMissingEvidence.ClientOrderID = "zl-1"
	zoneMissingEvidence.Status = "closed"
	zoneMissingEvidence.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"buy-0","side":"buy","qty":"1","price":"100","tif":"GTC"}}`)

	zoneAccepted := fixtureOrder(21)
	zoneAccepted.StrategyID = zoneStrategy
	zoneAccepted.Venue = zoneVenue
	zoneAccepted.AccountRef = "demo"
	zoneAccepted.EpisodeID = "ETHUSDT:ob:2"
	zoneAccepted.Side = "buy"
	zoneAccepted.ClientOrderID = "zl-2"
	zoneAccepted.Status = "accepted"
	zoneAccepted.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"buy-1","side":"buy","qty":"1","price":"100","tif":"GTC"}}`)

	zoneBuyCandidate := &zoneCandidate{
		AccountRef: "demo", CandidateKey: "ETHUSDT:ob:3", Symbol: "ETHUSDT", Active: false,
		Payload: meta(t, `{"status":"t1_be","legs":[{"name":"buy-0"}],"dust":null}`),
	}
	zoneBuyOnly := fixtureOrder(22)
	zoneBuyOnly.StrategyID = zoneStrategy
	zoneBuyOnly.Venue = zoneVenue
	zoneBuyOnly.AccountRef = "demo"
	zoneBuyOnly.EpisodeID = zoneBuyCandidate.CandidateKey
	zoneBuyOnly.Side = "buy"
	zoneBuyOnly.ClientOrderID = "zl-3"
	zoneBuyOnly.Status = "closed"
	zoneBuyOnly.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"buy-0","side":"buy","qty":"1","price":"100","tif":"GTC"},"zone_evidence":{"order_id":"1","status":"FILLED","trades":[{"id":"1","qty":"1","price":"100","time_ms":1000,"base_fee":"0"}]}}`)

	snap := &snapshot{
		orders:     []*mockOrder{sendingEntry, acceptedEntry, plannedEntry, rejectedEntry, missingQty, missingPriceEntry, missingPriceExit, noExit, zoneMissingEvidence, zoneAccepted, zoneBuyOnly},
		candidates: []*zoneCandidate{zoneBuyCandidate},
		ordersOK:   true, candidatesOK: true,
	}
	eps := buildEpisodes(snap)
	byID := map[string]episodeView{}
	for _, ep := range eps {
		byID[ep.EpisodeID] = ep
	}
	cases := []struct {
		id, state, reason string
	}{
		{"sending", "unresolved", "uncertain_leg"},
		{"accepted", "open", "awaiting_fill"},
		{"planned", "not_filled", "not_sent"},
		{"rejected", "not_filled", "rejected"},
		{"missingqty", "unresolved", "incomplete_evidence"},
		{"missingprice", "closed", "pnl_unrecorded"},
		{"noexit", "open", "awaiting_close_evidence"},
		{"ETHUSDT:ob:1", "unresolved", "incomplete_evidence"},
		{"ETHUSDT:ob:2", "open", "awaiting_fill"},
		{"ETHUSDT:ob:3", "unresolved", "incomplete_evidence"},
	}
	for _, tc := range cases {
		ep, ok := byID[tc.id]
		if !ok {
			t.Fatalf("episode %s missing from %+v", tc.id, eps)
		}
		if ep.State != tc.state || ep.Reason != tc.reason {
			t.Errorf("%s: state/reason = %s/%s, want %s/%s", tc.id, ep.State, ep.Reason, tc.state, tc.reason)
		}
	}
}

func TestZoneDustClosesWithRecordedDustPriceAndExactPnL(t *testing.T) {
	buy := fixtureOrder(40)
	buy.StrategyID = zoneStrategy
	buy.Venue = zoneVenue
	buy.AccountRef = "demo"
	buy.EpisodeID = "ETHUSDT:fvg:50"
	buy.Side = "buy"
	buy.ClientOrderID = "zl-buy-40"
	buy.BrokerOrderID = strptr("Z40")
	buy.Status = "closed"
	buy.Meta = meta(t, `{"zone_arm":"fvg","leg":{"name":"buy-0","side":"buy","qty":"3","price":"100","tif":"GTC"},"zone_evidence":{"order_id":"Z40","status":"FILLED","trades":[{"id":"1","qty":"3","price":"100","time_ms":10000,"base_fee":"0.003"}]}}`)
	sell := fixtureOrder(41)
	sell.StrategyID = zoneStrategy
	sell.Venue = zoneVenue
	sell.AccountRef = "demo"
	sell.EpisodeID = buy.EpisodeID
	sell.Side = "sell"
	sell.ClientOrderID = "zl-sell-41"
	sell.BrokerOrderID = strptr("Z41")
	sell.Status = "closed"
	sell.Meta = meta(t, `{"zone_arm":"fvg","leg":{"name":"t1","side":"sell","qty":"2.5","price":"110","tif":"GTC"},"zone_evidence":{"order_id":"Z41","status":"FILLED","trades":[{"id":"2","qty":"2.5","price":"110","time_ms":20000,"base_fee":"0"}]}}`)
	cand := &zoneCandidate{
		AccountRef: "demo", CandidateKey: buy.EpisodeID, Symbol: "ETHUSDT", Active: false,
		Payload: meta(t, `{"status":"t1_be","legs":[],"dust":"0.497","dust_price":"109","dust_reason":"lot_size"}`),
	}
	ep := buildZoneEpisode([]*mockOrder{buy, sell}, cand)
	if ep.State != "closed" || !ep.PnLKnown || ep.RealizedPnL == nil {
		t.Fatalf("dust episode = %+v", ep)
	}
	// 2.5*110 - 3*100 + 0.497*109 = 29.173
	if *ep.RealizedPnL != "29.173" {
		t.Fatalf("dust pnl = %s, want 29.173", *ep.RealizedPnL)
	}
}

func TestCandidateOnlyExcludedAndOrphanEpisodeUnresolved(t *testing.T) {
	candActive := &zoneCandidate{
		AccountRef: "demo", CandidateKey: "SOLUSDT:ob:10", Symbol: "SOLUSDT", Active: true,
		Payload: meta(t, `{"status":"active","legs":[{"name":"buy-0"}]}`),
	}
	candTerminal := &zoneCandidate{
		AccountRef: "demo", CandidateKey: "SOLUSDT:ob:11", Symbol: "SOLUSDT", Active: false,
		Payload: meta(t, `{"status":"t1_be","legs":[{"name":"buy-0"}]}`),
	}
	orphan := fixtureOrder(50)
	orphan.StrategyID = "SYN_STRATEGY"
	orphan.EpisodeID = "orphan"
	orphan.ClientOrderID = "orphan-x"
	orphan.Side = "sell"
	orphan.Status = "closed"
	snap := &snapshot{orders: []*mockOrder{orphan}, candidates: []*zoneCandidate{candActive, candTerminal}, ordersOK: true, candidatesOK: true}
	eps := buildEpisodes(snap)
	byID := map[string]episodeView{}
	for _, ep := range eps {
		byID[ep.EpisodeID] = ep
	}
	// AT HTTP forms its population from journal rows; zone candidates only
	// enrich journal-backed episodes.
	if _, ok := byID["SOLUSDT:ob:10"]; ok {
		t.Errorf("active candidate-only emitted without a journal leg: %+v", byID["SOLUSDT:ob:10"])
	}
	if _, ok := byID["SOLUSDT:ob:11"]; ok {
		t.Errorf("terminal candidate-only emitted without a journal leg: %+v", byID["SOLUSDT:ob:11"])
	}
	if len(eps) != 1 {
		t.Fatalf("episodes = %+v, want only the orphan journal episode", eps)
	}
	if ep := byID["orphan"]; ep.State != "unresolved" || ep.Reason != "incomplete_evidence" {
		t.Errorf("orphan = %s/%s", ep.State, ep.Reason)
	}
}

func TestMockExperimentsAggregatesLegCountsAndCorrectedEpisodePnL(t *testing.T) {
	level := func(id int64, leg, side, status, price string) *mockOrder {
		o := fixtureOrder(id)
		o.StrategyID = "level_plan.level-plan-v2-rule-1"
		o.Venue = "binance_spot_demo"
		o.AccountRef = "demo"
		o.EpisodeID = "lp-BTCUSDT-v3-p42"
		o.Side = side
		o.ClientOrderID = "lp-" + leg
		o.Status = status
		if side == "buy" {
			o.EntryPrice = strptr(price)
		} else {
			o.ExitPrice = strptr(price)
		}
		o.Meta = meta(t, `{"executor":"level_plan_mock","plan_id":42,"plan_version":3,"leg":"`+leg+`","filled_qty":"1","net_qty":"1","fill_observed_at":"2026-01-02T14:30:00Z"}`)
		return o
	}
	legacyEntry := fixtureOrder(10)
	legacyEntry.EpisodeID = "ep1"
	legacyEntry.ClientOrderID = "ep1"
	legacyEntry.Status = "closed"
	legacyEntry.EntryPrice = strptr("100")
	legacyEntry.ExitPrice = strptr("103")
	legacyEntry.RealizedPnL = strptr("3")
	legacyExit := fixtureOrder(11)
	legacyExit.EpisodeID = "ep1"
	legacyExit.ClientOrderID = "ep1-x"
	legacyExit.Side = "sell"
	legacyExit.Status = "closed"
	plannedOnly := fixtureOrder(20)
	plannedOnly.StrategyID = "SYN_PLANNED"
	plannedOnly.EpisodeID = "p1"
	plannedOnly.ClientOrderID = "p1"
	plannedOnly.Status = "planned"
	uncertain := fixtureOrder(21)
	uncertain.StrategyID = "SYN_UNCERTAIN"
	uncertain.EpisodeID = "u1"
	uncertain.ClientOrderID = "u1"
	uncertain.Status = "uncertain"
	closedUnpriced := fixtureOrder(22)
	closedUnpriced.StrategyID = "SYN_UNPRICED"
	closedUnpriced.EpisodeID = "up1"
	closedUnpriced.ClientOrderID = "up1"
	closedUnpriced.Status = "closed"

	snap := &snapshot{
		orders: []*mockOrder{
			level(1, "entry", "buy", "filled", "100"),
			level(2, "target", "sell", "filled", "110"),
			legacyEntry, legacyExit, plannedOnly, uncertain, closedUnpriced,
		},
		ordersOK: true, candidatesOK: true,
	}
	digest := readerParamsDigest("mock_experiments", map[string]*string{"strategy_id": nil})
	res := renderExperimentPage(experimentPageFromSnapshot(snap, 0, 100), 100, nil, 0, digest, time.Now().UTC())
	equalInt(t, res["total"], 5)
	data := res["data"].([]map[string]any)
	byStrategy := map[string]map[string]any{}
	for _, row := range data {
		byStrategy[row["strategy_id"].(string)] = row
	}
	levelRow := byStrategy["level_plan.level-plan-v2-rule-1"]
	if levelRow == nil {
		t.Fatal("level plan experiment missing")
	}
	equalInt(t, levelRow["planned_count"], 2)
	equalInt(t, levelRow["sent_count"], 2)
	equalInt(t, levelRow["filled_count"], 2)
	equalInt(t, levelRow["uncertain_count"], 0)
	if levelRow["episode_pnl_amount"] != "10" || levelRow["currency"] != "USDT" {
		t.Fatalf("level experiment = %+v, want pnl 10", levelRow)
	}
	legacyRow := byStrategy["SYN_STRATEGY"]
	if legacyRow["episode_pnl_amount"] != "3" || legacyRow["currency"] != "USD" {
		t.Fatalf("legacy experiment = %+v", legacyRow)
	}
	plannedRow := byStrategy["SYN_PLANNED"]
	if plannedRow["episode_pnl_amount"] != nil {
		t.Fatalf("planned-only pnl = %v, want null", plannedRow["episode_pnl_amount"])
	}
	equalInt(t, plannedRow["planned_count"], 1)
	equalInt(t, plannedRow["sent_count"], 0)
	uncertainRow := byStrategy["SYN_UNCERTAIN"]
	equalInt(t, uncertainRow["uncertain_count"], 1)
	unpricedRow := byStrategy["SYN_UNPRICED"]
	if unpricedRow["episode_pnl_amount"] != nil {
		t.Fatalf("unpriced pnl = %v, want null", unpricedRow["episode_pnl_amount"])
	}
	// The null pnl is explained by an unknown at its exact dotted path.
	unpricedIndex := -1
	for i, row := range data {
		if row["strategy_id"] == "SYN_UNPRICED" {
			unpricedIndex = i
		}
	}
	if unpricedIndex < 0 {
		t.Fatalf("SYN_UNPRICED row missing: %+v", data)
	}
	raw, _ := json.Marshal(res)
	wantUnknown := fmt.Sprintf(`"field":"data.%d.episode_pnl_amount","reason":"incomplete_evidence"`, unpricedIndex)
	if !strings.Contains(string(raw), wantUnknown) {
		t.Fatalf("unpriced unknown path missing %s: %s", wantUnknown, raw)
	}
}

// experimentPageFromSnapshot builds the same page snapshot the production
// loader returns, so tests exercise renderExperimentPage rather than a
// second renderer.
func experimentPageFromSnapshot(snap *snapshot, offset, limit int) *experimentPageSnapshot {
	page := &experimentPageSnapshot{
		ordersOK: snap.ordersOK, ordersReason: snap.ordersReason,
		candidatesOK: snap.candidatesOK, candQueried: snap.candQueried, candReason: snap.candReason,
	}
	if !snap.ordersOK {
		return page
	}
	if snap.ordersCap {
		page.evidenceCapped = true
	}
	exps := buildExperiments(snap)
	for _, e := range exps {
		page.headers = append(page.headers, experimentGroupHeader{
			strategyID: e.strategyID, venue: e.venue,
			planned: int64(e.planned), sent: int64(e.sent), filled: int64(e.filled), uncertain: int64(e.uncertain),
		})
	}
	start := offset
	if start < 0 {
		start = 0
	}
	if start > len(page.headers) {
		start = len(page.headers)
	}
	end := start + limit
	if end > len(page.headers) {
		end = len(page.headers)
	}
	page.pageHeaders = page.headers[start:end]
	page.dataAsOf = latestDataTime(snap.orders)
	pageGroups := map[string]bool{}
	hasZone := false
	for _, h := range page.pageHeaders {
		pageGroups[h.strategyID+"|"+h.venue] = true
		if h.strategyID == zoneStrategy && h.venue == zoneVenue {
			hasZone = true
		}
	}
	if !snap.ordersCap {
		for _, o := range snap.orders {
			if pageGroups[o.StrategyID+"|"+o.Venue] {
				page.orders = append(page.orders, o)
			}
		}
	}
	if hasZone {
		page.candQueried = true
		if snap.candidatesOK {
			page.candidates = snap.candidates
		}
	} else {
		page.candQueried = false
	}
	return page
}

func TestMockExperimentsIncludesZoneLadderEpisodePnL(t *testing.T) {
	buy := fixtureOrder(60)
	buy.StrategyID = zoneStrategy
	buy.Venue = zoneVenue
	buy.AccountRef = "demo"
	buy.EpisodeID = "SOLUSDT:ob:60"
	buy.Side = "buy"
	buy.Qty = strptr("2")
	buy.ClientOrderID = "zl-60"
	buy.Status = "closed"
	buy.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"buy-0","side":"buy","qty":"2","price":"50","tif":"GTC"},"zone_evidence":{"order_id":"Z60","status":"FILLED","trades":[{"id":"1","qty":"2","price":"50","time_ms":10000,"base_fee":"0"}]}}`)
	sell := fixtureOrder(61)
	sell.StrategyID = zoneStrategy
	sell.Venue = zoneVenue
	sell.AccountRef = "demo"
	sell.EpisodeID = buy.EpisodeID
	sell.Side = "sell"
	sell.Qty = strptr("2")
	sell.ClientOrderID = "zl-61"
	sell.Status = "closed"
	sell.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"t1","side":"sell","qty":"2","price":"55.5","tif":"GTC"},"zone_evidence":{"order_id":"Z61","status":"FILLED","trades":[{"id":"2","qty":"2","price":"55.5","time_ms":20000,"base_fee":"0"}]}}`)
	cand := &zoneCandidate{
		AccountRef: "demo", CandidateKey: buy.EpisodeID, Symbol: "SOLUSDT", Active: false,
		Payload: meta(t, `{"status":"t1_t2","legs":[],"dust":null}`),
	}
	snap := &snapshot{orders: []*mockOrder{buy, sell}, candidates: []*zoneCandidate{cand}, ordersOK: true, candidatesOK: true, candQueried: true}
	res := renderExperimentPage(experimentPageFromSnapshot(snap, 0, 100), 100, nil, 0, readerParamsDigest("mock_experiments", map[string]*string{"strategy_id": nil}), time.Now().UTC())
	row := rowByStrategy(t, res["data"], zoneStrategy)
	if row["episode_pnl_amount"] != "11" || row["currency"] != "USDT" {
		t.Fatalf("zone experiment = %+v, want pnl 11 (2*55.5 - 2*50)", row)
	}
	equalInt(t, row["planned_count"], 2)
	equalInt(t, row["filled_count"], 2)
}

func TestRenderRoundTripsPaginationCursorAndValidation(t *testing.T) {
	makeClosed := func(id int64, episode string, opened time.Time) []*mockOrder {
		entry := fixtureOrder(id)
		entry.EpisodeID = episode
		entry.ClientOrderID = episode
		entry.OpenedAt = timeptr(opened)
		entry.ClosedAt = timeptr(opened.Add(time.Hour))
		entry.EntryPrice = strptr("1")
		entry.ExitPrice = strptr("2")
		entry.RealizedPnL = strptr("1")
		exit := fixtureOrder(id + 1)
		exit.EpisodeID = episode
		exit.ClientOrderID = episode + "-x"
		exit.Side = "sell"
		exit.Status = "closed"
		return []*mockOrder{entry, exit}
	}
	digest := readerParamsDigest("mock_round_trips", map[string]*string{"strategy_id": nil, "venue": nil})
	orders := append(makeClosed(1, "late", time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)), makeClosed(3, "early", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))...)
	snap := &snapshot{orders: orders, ordersOK: true, candidatesOK: true}
	first := renderRoundTrips(snap, 1, nil, 0, digest, time.Now().UTC())
	equalInt(t, first["total"], 2)
	if first["truncated"] != true {
		t.Fatal("first page not truncated")
	}
	firstData := first["data"].([]map[string]any)
	if len(firstData) != 1 || firstData[0]["opened_at"] != "2026-01-01T00:00:00Z" {
		t.Fatalf("first page = %+v", firstData)
	}
	next, ok := first["next_cursor"].(string)
	if !ok || next == "" {
		t.Fatal("missing next cursor")
	}
	offset, callErr := decodeCursor(&next, digest)
	if callErr != nil || offset != 1 {
		t.Fatalf("cursor decode = %d, %v", offset, callErr)
	}
	second := renderRoundTrips(snap, 1, &next, offset, digest, time.Now().UTC())
	if second["truncated"] != false || len(second["data"].([]map[string]any)) != 1 {
		t.Fatalf("second page = %+v", second)
	}
	bad := "o1-00000000"
	if _, err := decodeCursor(&bad, digest); err == nil {
		t.Fatal("foreign digest cursor accepted")
	}

	if _, err := checkLimit(strptrInt(0)); err == nil {
		t.Fatal("limit 0 accepted")
	}
	if _, err := checkStrategyID(strptr("bad id; drop")); err == nil {
		t.Fatal("bad strategy accepted")
	}
	v := autotrader.MockRoundTripsParamsVenue("kis_live")
	if _, err := checkVenue(&v); err == nil {
		t.Fatal("live venue filter accepted")
	}
}

func strptrInt(i int) *int { return &i }

func TestSourceFailureAndCapProduceUnknownEnvelope(t *testing.T) {
	digest := readerParamsDigest("mock_round_trips", map[string]*string{"strategy_id": nil, "venue": nil})
	failed := &snapshot{ordersOK: false, ordersReason: reasonUpstreamError, candidatesOK: true}
	res := renderRoundTrips(failed, 100, nil, 0, digest, time.Now().UTC())
	if res["total"] != nil || len(res["data"].([]map[string]any)) != 0 {
		t.Fatalf("failed source = %+v", res)
	}
	unknowns := res["unknowns"].([]map[string]string)
	found := false
	for _, u := range unknowns {
		if u["field"] == "source.mock_strategy_orders" && u["reason"] == reasonUpstreamError {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing source unknown: %+v", unknowns)
	}
	capped := &snapshot{ordersOK: true, ordersCap: true, candidatesOK: true}
	res = renderRoundTrips(capped, 100, nil, 0, digest, time.Now().UTC())
	if res["total"] != nil || len(res["data"].([]map[string]any)) != 0 {
		t.Fatalf("capped source = %+v", res)
	}

	exp := renderExperimentPage(&experimentPageSnapshot{ordersOK: false, ordersReason: reasonUnavailable}, 100, nil, 0,
		readerParamsDigest("mock_experiments", map[string]*string{"strategy_id": nil}), time.Now().UTC())
	if exp["total"] != nil || len(exp["data"].([]map[string]any)) != 0 {
		t.Fatalf("failed experiments source = %+v", exp)
	}
}

func TestExponentNotationParsesExactlyAndRendersFixedPoint(t *testing.T) {
	for input, want := range map[string]string{
		"1E-8":       "0.00000001",
		"1.5e+2":     "150",
		"-2.5E-3":    "-0.0025",
		"0E-18":      "0",
		"123456E-18": "0.000000000000123456",
	} {
		got, ok := canonicalDecimal(input)
		if !ok || got != want {
			t.Errorf("canonicalDecimal(%q) = %q, %v; want %q", input, got, ok, want)
		}
	}
	if _, ok := canonicalDecimal("1E-101"); ok {
		t.Fatal("exponent beyond bound accepted")
	}
	if _, ok := canonicalDecimal(strings.Repeat("1", maxDecimalDigits+1)); ok {
		t.Fatal("mantissa beyond bound accepted")
	}
	if _, ok := canonicalDecimal("1." + strings.Repeat("0", maxDecimalScale) + "1E-101"); ok {
		t.Fatal("resulting scale beyond bound accepted")
	}
	// A level-plan net_qty in exponent form must not fall back to gross qty.
	t0 := time.Date(2026, 1, 2, 14, 30, 0, 0, time.UTC)
	entry := fixtureOrder(1)
	entry.StrategyID = "level_plan.v1"
	entry.Venue = "binance_spot_demo"
	entry.EpisodeID = "lp-ETH-v1-p1"
	entry.Side = "buy"
	entry.Status = "filled"
	entry.EntryPrice = strptr("100")
	entry.OpenedAt = timeptr(t0)
	entry.Meta = meta(t, `{"executor":"level_plan_mock","plan_id":1,"plan_version":1,"leg":"entry","filled_qty":"1E-8","net_qty":"1E-8","fill_observed_at":"2026-01-02T14:30:01Z"}`)
	exit := fixtureOrder(2)
	exit.StrategyID = entry.StrategyID
	exit.Venue = entry.Venue
	exit.EpisodeID = entry.EpisodeID
	exit.Side = "sell"
	exit.Status = "filled"
	exit.ExitPrice = strptr("110")
	exit.Meta = meta(t, `{"executor":"level_plan_mock","plan_id":1,"plan_version":1,"leg":"target","filled_qty":"1E-8","net_qty":"1E-8","fill_observed_at":"2026-01-02T14:30:02Z"}`)
	ep := buildLevelPlanEpisode([]*mockOrder{entry, exit})
	if ep.State != "closed" || ep.RealizedPnL == nil || *ep.RealizedPnL != "0.0000001" {
		t.Fatalf("exponent level episode = %+v", ep)
	}
}

func TestZoneSellBaseFeeConsumesInventory(t *testing.T) {
	buy := fixtureOrder(40)
	buy.StrategyID = zoneStrategy
	buy.Venue = zoneVenue
	buy.AccountRef = "demo"
	buy.EpisodeID = "ETHUSDT:ob:40"
	buy.Side = "buy"
	buy.ClientOrderID = "zl-40"
	buy.Status = "closed"
	buy.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"buy-0","side":"buy","qty":"1","price":"100","tif":"GTC"},"zone_evidence":{"order_id":"1","status":"FILLED","trades":[{"id":"1","qty":"1","price":"100","time_ms":10000,"base_fee":"0"}]}}`)
	sell := fixtureOrder(41)
	sell.StrategyID = zoneStrategy
	sell.Venue = zoneVenue
	sell.AccountRef = "demo"
	sell.EpisodeID = buy.EpisodeID
	sell.Side = "sell"
	sell.ClientOrderID = "zl-41"
	sell.Status = "closed"
	sell.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"t1","side":"sell","qty":"0.99","price":"110","tif":"GTC"},"zone_evidence":{"order_id":"2","status":"FILLED","trades":[{"id":"2","qty":"0.99","price":"110","time_ms":20000,"base_fee":"0.01"}]}}`)
	cand := &zoneCandidate{AccountRef: "demo", CandidateKey: buy.EpisodeID, Symbol: "ETHUSDT", Active: false,
		Payload: meta(t, `{"status":"t1_t2","legs":[],"dust":null}`)}
	ep := buildZoneEpisode([]*mockOrder{buy, sell}, cand)
	if ep.State != "closed" || !ep.PnLKnown || ep.RealizedPnL == nil || *ep.RealizedPnL != "8.9" {
		t.Fatalf("sell base fee episode = %+v, want closed pnl 8.9 (0.99*110 - 1*100)", ep)
	}
}

func TestZoneSellBaseFeeOverspendIsUnresolvedNotClosed(t *testing.T) {
	buy := fixtureOrder(42)
	buy.StrategyID = zoneStrategy
	buy.Venue = zoneVenue
	buy.AccountRef = "demo"
	buy.EpisodeID = "ETHUSDT:ob:42"
	buy.Side = "buy"
	buy.ClientOrderID = "zl-42"
	buy.Status = "closed"
	buy.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"buy-0","side":"buy","qty":"1","price":"100","tif":"GTC"},"zone_evidence":{"order_id":"1","status":"FILLED","trades":[{"id":"1","qty":"1","price":"100","time_ms":10000,"base_fee":"0"}]}}`)
	sell := fixtureOrder(43)
	sell.StrategyID = zoneStrategy
	sell.Venue = zoneVenue
	sell.AccountRef = "demo"
	sell.EpisodeID = buy.EpisodeID
	sell.Side = "sell"
	sell.ClientOrderID = "zl-43"
	sell.Status = "closed"
	sell.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"t1","side":"sell","qty":"0.9995","price":"110","tif":"GTC"},"zone_evidence":{"order_id":"2","status":"FILLED","trades":[{"id":"2","qty":"0.9995","price":"110","time_ms":20000,"base_fee":"0.001"}]}}`)
	cand := &zoneCandidate{AccountRef: "demo", CandidateKey: buy.EpisodeID, Symbol: "ETHUSDT", Active: false,
		Payload: meta(t, `{"status":"t1_t2","legs":[],"dust":null}`)}
	ep := buildZoneEpisode([]*mockOrder{buy, sell}, cand)
	if ep.State != "unresolved" || ep.Reason != "incomplete_evidence" || ep.PnLKnown || ep.RealizedPnL != nil {
		t.Fatalf("overspend episode = %+v, want unresolved incomplete_evidence with no pnl", ep)
	}
	snap := &snapshot{orders: []*mockOrder{buy, sell}, candidates: []*zoneCandidate{cand}, ordersOK: true, candidatesOK: true, candQueried: true}
	res := renderRoundTrips(snap, 100, nil, 0, readerParamsDigest("mock_round_trips", map[string]*string{"strategy_id": nil, "venue": nil}), time.Now().UTC())
	row := rowByStrategy(t, res["data"], zoneStrategy)
	if row["state"] != "unresolved" || row["reason"] != "incomplete_evidence" || row["realized_pnl_amount"] != nil {
		t.Fatalf("overspend round trip = %+v, want unresolved with no pnl", row)
	}
	exps := buildExperiments(snap)
	if len(exps) != 1 || exps[0].strategyID != zoneStrategy || exps[0].pnl != nil || exps[0].filled != 2 {
		t.Fatalf("overspend experiments = %+v, want null pnl with counts kept", exps)
	}
}

func TestZoneTerminalDustCloseWithoutSellFill(t *testing.T) {
	buy := fixtureOrder(52)
	buy.StrategyID = zoneStrategy
	buy.Venue = zoneVenue
	buy.AccountRef = "demo"
	buy.EpisodeID = "ETHUSDT:ob:52"
	buy.Side = "buy"
	buy.ClientOrderID = "zl-52"
	buy.Status = "closed"
	buy.Qty = strptr("0.02")
	buy.EntryPrice = strptr("100")
	buy.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"buy-0","side":"buy","qty":"0.020","price":"100","tif":"GTC"},"zone_evidence":{"order_id":"1","status":"FILLED","trades":[{"id":"1","qty":"0.020","price":"100","time_ms":10000,"base_fee":"0"}]}}`)
	cand := &zoneCandidate{AccountRef: "demo", CandidateKey: buy.EpisodeID, Symbol: "ETHUSDT", Active: false,
		Payload: meta(t, `{"status":"stopped","legs":[],"dust":"0.02","dust_price":"95","dust_reason":"min_notional"}`)}
	ep := buildZoneEpisode([]*mockOrder{buy}, cand)
	if ep.State != "closed" || ep.Reason != "" || !ep.PnLKnown || ep.RealizedPnL == nil || *ep.RealizedPnL != "-0.1" {
		t.Fatalf("terminal dust episode = %+v, want closed pnl -0.1 (0.02*95 - 0.02*100)", ep)
	}
	if ep.ExitPrice != nil || ep.ClosedAt != nil || ep.FillTime != nil {
		t.Fatalf("sell-only fields = exit:%v closed:%v fill:%v, want unknown without a sell fill", ep.ExitPrice, ep.ClosedAt, ep.FillTime)
	}
	snap := &snapshot{orders: []*mockOrder{buy}, candidates: []*zoneCandidate{cand}, ordersOK: true, candidatesOK: true}
	exps := buildExperiments(snap)
	if len(exps) != 1 || exps[0].strategyID != zoneStrategy || exps[0].venue != zoneVenue || exps[0].pnl == nil || *exps[0].pnl != "-0.1" {
		t.Fatalf("experiments = %+v, want zone episode pnl -0.1", exps)
	}
}

func TestCursorOffsetIsBoundedBeforeArithmetic(t *testing.T) {
	digest := readerParamsDigest("mock_round_trips", map[string]*string{"strategy_id": nil, "venue": nil})
	for _, raw := range []string{
		fmt.Sprintf("o%d-%s", maxCursorOffset+1, digest),
		fmt.Sprintf("o%d-%s", int(^uint(0)>>1), digest),
	} {
		if _, err := decodeCursor(&raw, digest); err == nil {
			t.Fatalf("cursor offset beyond bound accepted: %q", raw)
		}
	}
	ok := encodeCursor(maxCursorOffset, digest)
	if offset, err := decodeCursor(&ok, digest); err != nil || offset != maxCursorOffset {
		t.Fatalf("bounded cursor decode = %d, %v", offset, err)
	}
}

func TestMoreThanFiveThousandCandidatesDoNotEmptyRoundTrips(t *testing.T) {
	legacyEntry := fixtureOrder(1)
	legacyEntry.EpisodeID = "ep1"
	legacyEntry.ClientOrderID = "ep1"
	legacyEntry.OpenedAt = timeptr(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	legacyEntry.ClosedAt = timeptr(time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC))
	legacyEntry.EntryPrice = strptr("1")
	legacyEntry.ExitPrice = strptr("2")
	legacyEntry.RealizedPnL = strptr("1")
	cands := make([]*zoneCandidate, maxSourceRows+1)
	for i := range cands {
		cands[i] = &zoneCandidate{
			AccountRef: "demo", CandidateKey: fmt.Sprintf("SYM:ob:%06d", i), Symbol: "SYM", Active: false,
			Payload: meta(t, `{"status":"unfilled","legs":[]}`),
		}
	}
	snap := &snapshot{orders: []*mockOrder{legacyEntry}, candidates: cands, ordersOK: true, candidatesOK: true, candQueried: true}
	res := renderRoundTrips(snap, 100, nil, 0, readerParamsDigest("mock_round_trips", map[string]*string{"strategy_id": nil, "venue": nil}), time.Now().UTC())
	total, ok := res["total"].(int)
	if !ok || total != 1 {
		t.Fatalf("total = %v, want 1 journal episode (candidate-only rows excluded)", res["total"])
	}
	data := res["data"].([]map[string]any)
	if len(data) != 1 || data[0]["strategy_id"] != legacyEntry.StrategyID {
		t.Fatalf("page = %+v, want the journal episode", data)
	}
}

// A candidate read failure hides a dust-dependent zone close. The zone
// aggregate P&L must be null even while another priced close exists, while
// journal counts and another strategy's P&L survive.
func TestExperimentCandidateFailureKeepsCountsAndUnaffectedGroup(t *testing.T) {
	pricedBuy := fixtureOrder(70)
	pricedBuy.StrategyID = zoneStrategy
	pricedBuy.Venue = zoneVenue
	pricedBuy.AccountRef = "demo"
	pricedBuy.EpisodeID = "SOLUSDT:ob:70"
	pricedBuy.ClientOrderID = "zl-70"
	pricedBuy.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"buy-0","side":"buy","qty":"1","price":"50","tif":"GTC"},"zone_evidence":{"order_id":"1","status":"FILLED","trades":[{"id":"1","qty":"1","price":"50","time_ms":10000,"base_fee":"0"}]}}`)
	pricedSell := fixtureOrder(71)
	pricedSell.StrategyID = zoneStrategy
	pricedSell.Venue = zoneVenue
	pricedSell.AccountRef = "demo"
	pricedSell.EpisodeID = pricedBuy.EpisodeID
	pricedSell.Side = "sell"
	pricedSell.ClientOrderID = "zl-71"
	pricedSell.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"t1","side":"sell","qty":"1","price":"55","tif":"GTC"},"zone_evidence":{"order_id":"2","status":"FILLED","trades":[{"id":"2","qty":"1","price":"55","time_ms":20000,"base_fee":"0"}]}}`)
	dustBuy := fixtureOrder(72)
	dustBuy.StrategyID = zoneStrategy
	dustBuy.Venue = zoneVenue
	dustBuy.AccountRef = "demo"
	dustBuy.EpisodeID = "SOLUSDT:ob:72"
	dustBuy.ClientOrderID = "zl-72"
	dustBuy.Qty = strptr("0.02")
	dustBuy.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"buy-0","side":"buy","qty":"0.02","price":"100","tif":"GTC"},"zone_evidence":{"order_id":"3","status":"FILLED","trades":[{"id":"3","qty":"0.02","price":"100","time_ms":30000,"base_fee":"0"}]}}`)
	otherEntry := fixtureOrder(80)
	otherEntry.StrategyID = "SYN_PRICED"
	otherEntry.EpisodeID = "priced"
	otherEntry.ClientOrderID = "priced"
	otherEntry.RealizedPnL = strptr("3")
	otherEntry.EntryPrice = strptr("100")
	otherEntry.ExitPrice = strptr("103")
	otherExit := fixtureOrder(81)
	otherExit.StrategyID = "SYN_PRICED"
	otherExit.EpisodeID = "priced"
	otherExit.Side = "sell"
	otherExit.Status = "closed"
	snap := &snapshot{
		orders:       []*mockOrder{pricedBuy, pricedSell, dustBuy, otherEntry, otherExit},
		ordersOK:     true,
		candidatesOK: false, candQueried: true, candReason: reasonUpstreamError,
	}
	res := renderExperimentPage(experimentPageFromSnapshot(snap, 0, 100), 100, nil, 0, readerParamsDigest("mock_experiments", map[string]*string{"strategy_id": nil}), time.Now().UTC())
	n := len(res["data"].([]map[string]any))
	if n != 2 {
		t.Fatalf("groups = %d, want 2", n)
	}
	zone := rowByStrategy(t, res["data"], zoneStrategy)
	if zone["episode_pnl_amount"] != nil || zone["currency"] != "USDT" {
		t.Fatalf("zone experiment with hidden dust close = %+v, want null pnl", zone)
	}
	equalInt(t, zone["planned_count"], 3)
	equalInt(t, zone["sent_count"], 3)
	equalInt(t, zone["filled_count"], 3)
	other := rowByStrategy(t, res["data"], "SYN_PRICED")
	if other["episode_pnl_amount"] != "3" || other["currency"] != "USD" {
		t.Fatalf("unaffected experiment = %+v, want pnl 3", other)
	}
	raw, _ := json.Marshal(res)
	if !strings.Contains(string(raw), `"field":"data.1.episode_pnl_amount","reason":"incomplete_evidence"`) {
		t.Fatalf("missing zone incomplete unknown: %s", raw)
	}
}

func TestExperimentCandidateFailureMarksZonePnLUnknown(t *testing.T) {
	buy := fixtureOrder(60)
	buy.StrategyID = zoneStrategy
	buy.Venue = zoneVenue
	buy.AccountRef = "demo"
	buy.EpisodeID = "SOLUSDT:ob:60"
	buy.Side = "buy"
	buy.ClientOrderID = "zl-60"
	buy.Status = "closed"
	buy.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"buy-0","side":"buy","qty":"1","price":"50","tif":"GTC"},"zone_evidence":{"order_id":"1","status":"FILLED","trades":[{"id":"1","qty":"1","price":"50","time_ms":10000,"base_fee":"0"}]}}`)
	sell := fixtureOrder(61)
	sell.StrategyID = zoneStrategy
	sell.Venue = zoneVenue
	sell.AccountRef = "demo"
	sell.EpisodeID = buy.EpisodeID
	sell.Side = "sell"
	sell.ClientOrderID = "zl-61"
	sell.Status = "closed"
	sell.Meta = meta(t, `{"zone_arm":"ob","leg":{"name":"t1","side":"sell","qty":"1","price":"55","tif":"GTC"},"zone_evidence":{"order_id":"2","status":"FILLED","trades":[{"id":"2","qty":"1","price":"55","time_ms":20000,"base_fee":"0"}]}}`)
	snap := &snapshot{orders: []*mockOrder{buy, sell}, ordersOK: true, candidatesOK: false, candQueried: true, candReason: reasonUpstreamError}
	res := renderExperimentPage(experimentPageFromSnapshot(snap, 0, 100), 100, nil, 0, readerParamsDigest("mock_experiments", map[string]*string{"strategy_id": nil}), time.Now().UTC())
	row := rowByStrategy(t, res["data"], zoneStrategy)
	if row["episode_pnl_amount"] != nil || row["currency"] != "USDT" {
		t.Fatalf("zone experiment with candidate failure = %+v", row)
	}
	equalInt(t, row["planned_count"], 2)
	raw, _ := json.Marshal(res)
	if !strings.Contains(string(raw), `"field":"data.0.episode_pnl_amount","reason":"incomplete_evidence"`) {
		t.Fatalf("missing incomplete_evidence unknown: %s", raw)
	}
}

func TestZoneReferencesIncludeAccountIdentity(t *testing.T) {
	mk := func(account string) episodeView {
		o := fixtureOrder(1)
		o.StrategyID = zoneStrategy
		o.Venue = zoneVenue
		o.AccountRef = account
		o.EpisodeID = "BTCUSDT:ob:1"
		return buildZoneEpisode([]*mockOrder{o}, nil)
	}
	a, b := mk("account-a"), mk("account-b")
	if a.RefKey == b.RefKey {
		t.Fatalf("two accounts share RefKey %q", a.RefKey)
	}
	if a.rowMap()["round_trip_ref"] == b.rowMap()["round_trip_ref"] {
		t.Fatal("two accounts share round_trip_ref")
	}
}

func TestUndatedEpisodesSortLastAndHTTPCursorIsRejected(t *testing.T) {
	dated := fixtureOrder(1)
	dated.EpisodeID = "dated"
	dated.ClientOrderID = "dated"
	dated.Status = "closed"
	dated.OpenedAt = timeptr(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	dated.EntryPrice = strptr("1")
	dated.ExitPrice = strptr("2")
	dated.RealizedPnL = strptr("1")
	undated := fixtureOrder(2)
	undated.EpisodeID = "undated"
	undated.ClientOrderID = "undated"
	undated.Status = "closed"
	undated.EntryPrice = strptr("1")
	undated.ExitPrice = strptr("2")
	undated.RealizedPnL = strptr("1")
	snap := &snapshot{orders: []*mockOrder{dated, undated}, ordersOK: true, candidatesOK: true}
	digest := readerParamsDigest("mock_round_trips", map[string]*string{"strategy_id": nil, "venue": nil})
	res := renderRoundTrips(snap, 1, nil, 0, digest, time.Now().UTC())
	first := res["data"].([]map[string]any)[0]
	if first["opened_at"] != "2026-01-02T00:00:00Z" {
		t.Fatalf("first page row = %+v, want dated episode first", first)
	}
	httpDigest := paramsDigest("mock_round_trips", map[string]*string{"strategy_id": nil, "venue": nil})
	if httpDigest == digest {
		t.Fatal("DB reader cursor digest equals HTTP digest")
	}
	httpCursor := encodeCursor(1, httpDigest)
	if _, err := decodeCursor(&httpCursor, digest); err == nil {
		t.Fatal("HTTP cursor accepted by DB reader")
	}
}

func TestEmptyResultUnknownsIsArray(t *testing.T) {
	snap := &snapshot{ordersOK: true, candidatesOK: true}
	res := renderRoundTrips(snap, 100, nil, 0, readerParamsDigest("mock_round_trips", map[string]*string{"strategy_id": nil, "venue": nil}), time.Now().UTC())
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"unknowns":[]`) {
		t.Fatalf("empty result unknowns not array: %s", raw)
	}
}
