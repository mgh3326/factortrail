package predictions

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var planPublished = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

func goodPlan() TradePlan {
	return TradePlan{
		AuthorKind: AuthorAnalyst, Author: "쉽알남", Symbol: "BINANCE:BTCUSDT", TF: "1d", Side: SideLong,
		PublishedAt: planPublished, EntryLow: "57157.25", EntryHigh: "58748.73", EntryRule: RuleTouch,
		Stop: "56000", Targets: []string{"62000", "65000"}, Partial: PartialHalf, ExpiresAt: planPublished.Add(14 * 24 * time.Hour),
	}
}

func TestTradePlanValidateAcceptsAGoodLongAndItsMirror(t *testing.T) {
	if err := goodPlan().Validate(); err != nil {
		t.Fatalf("good long: %v", err)
	}
	short := goodPlan()
	short.Side, short.Stop, short.Targets = SideShort, "60000", []string{"55000", "50000", "45000"}
	if err := short.Validate(); err != nil {
		t.Fatalf("good short: %v", err)
	}
	point := goodPlan()
	point.EntryLow, point.EntryHigh, point.Targets = "45678.98", "45678.98", []string{"48000"}
	point.Stop = "44000"
	if err := point.Validate(); err != nil {
		t.Fatalf("a one-price zone: %v", err)
	}
}

func TestTradePlanValidateRefusals(t *testing.T) {
	for name, mutate := range map[string]func(*TradePlan){
		"author kind":          func(p *TradePlan) { p.AuthorKind = "robot" },
		"empty author":         func(p *TradePlan) { p.Author = " " },
		"symbol":               func(p *TradePlan) { p.Symbol = "BTCUSDT" },
		"tf":                   func(p *TradePlan) { p.TF = "2h" },
		"side":                 func(p *TradePlan) { p.Side = "flat" },
		"entry rule":           func(p *TradePlan) { p.EntryRule = "limit" },
		"partial":              func(p *TradePlan) { p.Partial = "third" },
		"expiry not after":     func(p *TradePlan) { p.ExpiresAt = p.PublishedAt },
		"window too long":      func(p *TradePlan) { p.TF, p.ExpiresAt = "15m", p.PublishedAt.Add(2001*15*time.Minute) },
		"no whole bar":         func(p *TradePlan) { p.TF, p.ExpiresAt = "1d", p.PublishedAt.Add(time.Second).Add(23*time.Hour) },
		"zone inverted":        func(p *TradePlan) { p.EntryLow, p.EntryHigh = "58748.73", "57157.25" },
		"decimal text":         func(p *TradePlan) { p.EntryLow = "5.7e4" },
		"zero stop":            func(p *TradePlan) { p.Stop = "0" },
		"long stop in zone":    func(p *TradePlan) { p.Stop = "57157.25" },
		"no targets":           func(p *TradePlan) { p.Targets = nil },
		"four targets":         func(p *TradePlan) { p.Targets = []string{"62000", "63000", "64000", "65000"} },
		"first target in zone": func(p *TradePlan) { p.Targets = []string{"58748.73"} },
		"targets not rising":   func(p *TradePlan) { p.Targets = []string{"65000", "62000"} },
		"short stop below":     func(p *TradePlan) { p.Side, p.Targets = SideShort, []string{"50000"} },
		"short targets rise":   func(p *TradePlan) { p.Side, p.Stop, p.Targets = SideShort, "60000", []string{"50000", "55000"} },
		"source ref":           func(p *TradePlan) { p.SourceRef = strings.Repeat("x", MaxSourceRef+1) },
	} {
		p := goodPlan()
		mutate(&p)
		if err := p.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPlanFilterValidate(t *testing.T) {
	for _, f := range []PlanFilter{{AuthorKind: "robot"}, {RecordMode: "blind"}, {Symbol: "x"}, {Limit: 201}} {
		if err := f.Validate(); err == nil {
			t.Errorf("%+v accepted", f)
		}
	}
	if err := (PlanFilter{AuthorKind: AuthorRule, RecordMode: RecordRetro, Symbol: "BINANCE:BTCUSDT", Limit: 10}).Validate(); err != nil {
		t.Error(err)
	}
}

func TestInsertPlanNeedsTheServerContext(t *testing.T) {
	s := &Store{} // refused before the pool is used
	for _, c := range []json.RawMessage{nil, json.RawMessage(`[]`), json.RawMessage(`null`), json.RawMessage(`not json`)} {
		p := goodPlan()
		p.Context = c
		if _, err := s.InsertPlan(t.Context(), p); err == nil || !strings.Contains(err.Error(), "context") {
			t.Errorf("context %q: err = %v", c, err)
		}
	}
}
