package plancontext

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

var published = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func plan() predictions.TradePlan {
	return predictions.TradePlan{Symbol: "BINANCE:BTCUSDT", TF: "1h", PublishedAt: published}
}

type fakeContext struct {
	mc      autotrader.MarketContext
	err     error
	market  string
	symbol  string
	asOf    time.Time
	invoked int
}

func (f *fakeContext) MarketContext(_ context.Context, market, symbol string, asOf time.Time) (autotrader.MarketContext, error) {
	f.invoked++
	f.market, f.symbol, f.asOf = market, symbol, asOf
	return f.mc, f.err
}

func apiItem(event, known string, extra map[string]any) map[string]any {
	m := map[string]any{"event_time": event, "known_at": known, "backfilled": false}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func build(t *testing.T, b Builder) Snapshot {
	t.Helper()
	raw, err := b.Build(context.Background(), plan())
	if err != nil {
		t.Fatal(err)
	}
	var s Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func okPart(items ...map[string]any) autotrader.MarketContextPart {
	return autotrader.MarketContextPart{Status: "ok", Source: "binance_usdm", Items: items}
}

func TestAValueReceivedAfterPublicationIsLabelledBackfilledAndNeverFeedsTheBucket(t *testing.T) {
	older := apiItem("2026-12-12T08:00:00Z", "2026-12-12T08:00:05Z", map[string]any{"funding_rate": "-0.0001"})
	// AT did not flag this one, but it first arrived five minutes after the plan was published
	late := apiItem("2026-12-12T09:30:00Z", "2026-12-12T10:05:00Z", map[string]any{"funding_rate": "0.0005"})
	fake := &fakeContext{mc: autotrader.MarketContext{FundingRate: okPart(late, older)}}
	s := build(t, Builder{Context: fake})
	f := s.FundingRate
	if f.Backfilled || f.Value["funding_rate"] != "-0.0001" {
		t.Fatalf("funding = %+v, want the value known at published_at (-0.0001)", f)
	}
	if f.ObservedAt == nil || !f.ObservedAt.Equal(time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)) || f.FirstReceivedAt == nil || !f.FirstReceivedAt.Equal(time.Date(2026, 12, 12, 8, 0, 5, 0, time.UTC)) {
		t.Errorf("times = %v / %v, want the observed and first-received times of the item used", f.ObservedAt, f.FirstReceivedAt)
	}
	flags := map[string]bool{}
	for _, it := range f.Items {
		flags[it["funding_rate"].(string)] = it["backfilled"].(bool)
	}
	if flags["-0.0001"] || !flags["0.0005"] {
		t.Errorf("item flags = %v, want only the late value labelled backfilled", flags)
	}
	raw, _ := json.Marshal(s)
	if got := Buckets(raw, "live")["funding"]; got != "lt0" {
		t.Errorf("live bucket = %s, want lt0 from the value known at published_at", got)
	}
	if fake.market != "crypto" || fake.symbol != "BTCUSDT" || !fake.asOf.Equal(published) {
		t.Errorf("API call = %s %s %v, want crypto BTCUSDT as_of published_at", fake.market, fake.symbol, fake.asOf)
	}
}

func TestOnlyBackfilledValuesAreNaForALivePlanAndLabelledForARetroOne(t *testing.T) {
	late := apiItem("2026-12-12T09:30:00Z", "2026-12-12T10:05:00Z", map[string]any{"funding_rate": "0.0005"})
	part := okPart(late)
	part.Status, part.Backfilled = "backfilled", true
	s := build(t, Builder{Context: &fakeContext{mc: autotrader.MarketContext{FundingRate: part}}})
	if !s.FundingRate.Backfilled || s.FundingRate.Value["funding_rate"] != "0.0005" {
		t.Fatalf("funding = %+v, want the value stored with backfilled=true", s.FundingRate)
	}
	raw, _ := json.Marshal(s)
	if got := Buckets(raw, predictions.RecordLive)["funding"]; got != "na" {
		t.Errorf("live bucket = %s, want na", got)
	}
	if got := Buckets(raw, predictions.RecordRetro)["funding"]; got != "ge0_backfilled" {
		t.Errorf("retro bucket = %s, want ge0_backfilled", got)
	}
}

func TestMissingAPIAndFailuresAreUnavailableNeverZero(t *testing.T) {
	for name, tc := range map[string]struct {
		b      Builder
		reason string
	}{
		"not configured": {Builder{}, ReasonAPIMissing},
		"feature off":    {Builder{Context: &fakeContext{err: &autotrader.CallError{Code: autotrader.ErrorCodeFeatureOff, Status: 404}}}, ReasonAPIMissing},
		"upstream error": {Builder{Context: &fakeContext{err: errors.New("boom")}}, ReasonAPIUnavailable},
	} {
		s := build(t, tc.b)
		for part, p := range map[string]Part{"funding": s.FundingRate, "oi": s.OpenInterest, "symbol flow": s.SymbolInvestorFlow, "market flow": s.MarketInvestorFlow, "program": s.ProgramTrading, "short/credit": s.ShortCredit} {
			if p.Unavailable != tc.reason || len(p.Value) != 0 || len(p.Items) != 0 {
				t.Errorf("%s / %s = %+v, want unavailable %s and no value", name, part, p, tc.reason)
			}
		}
		if s.MarketTemperature.Unavailable != ReasonNotInAPI {
			t.Errorf("%s: temperature = %+v", name, s.MarketTemperature)
		}
		raw, _ := json.Marshal(s)
		if b := Buckets(raw, "live"); b["funding"] != "na" || b["volume"] != "na" {
			t.Errorf("%s: buckets = %v, want na", name, b)
		}
	}
	// AT's own not_available keeps its reason, and an unsupported part says so
	s := build(t, Builder{Context: &fakeContext{mc: autotrader.MarketContext{
		FundingRate:        autotrader.MarketContextPart{Status: "not_available", Reason: "provider_error"},
		SymbolInvestorFlow: autotrader.MarketContextPart{Status: "unsupported", Reason: "market_not_supported"},
	}}})
	if s.FundingRate.Unavailable != "at_provider_error" || s.SymbolInvestorFlow.Unavailable != "market_not_supported" {
		t.Errorf("funding %q, symbol flow %q", s.FundingRate.Unavailable, s.SymbolInvestorFlow.Unavailable)
	}
}

func TestOpenInterestChangeNeedsTwoItems(t *testing.T) {
	a := apiItem("2026-12-12T09:00:00Z", "2026-12-12T09:00:03Z", map[string]any{"open_interest": "1000"})
	b := apiItem("2026-12-12T09:55:00Z", "2026-12-12T09:55:02Z", map[string]any{"open_interest": "1100"})
	s := build(t, Builder{Context: &fakeContext{mc: autotrader.MarketContext{OpenInterest: okPart(b, a)}}})
	if got := s.OpenInterest.Value["open_interest_change"]; got != "0.100000" {
		t.Errorf("open interest change = %q, want 0.100000", got)
	}
	s = build(t, Builder{Context: &fakeContext{mc: autotrader.MarketContext{OpenInterest: okPart(a)}}})
	if _, ok := s.OpenInterest.Value["open_interest_change"]; ok || s.OpenInterest.Value["open_interest"] != "1000" {
		t.Errorf("one item: %+v, want the level and no change", s.OpenInterest)
	}
}

func bars21(volumes func(i int) string) []Bar {
	var out []Bar
	start := published.Add(-21 * time.Hour)
	for i := 0; i < 21; i++ {
		open := start.Add(time.Duration(i) * time.Hour)
		out = append(out, Bar{OpenAt: open, CloseAt: open.Add(time.Hour), Volume: volumes(i), Source: "binance_public"})
	}
	return out
}

func barsFn(bars []Bar, err error) Bars {
	return func(context.Context, predictionscore.Symbol, string, time.Time, int) ([]Bar, error) { return bars, err }
}

func TestVolumeRatioAgainstTheTwentyBarsBeforeTheLastClosedBar(t *testing.T) {
	bars := bars21(func(i int) string {
		if i == 20 {
			return "150"
		}
		return "100"
	})
	s := build(t, Builder{Bars: barsFn(bars, nil)})
	v := s.Volume
	if v.Value["ratio"] != "1.500000" || v.Value["avg_20"] != "100.00000000" || v.Value["last_volume"] != "150" {
		t.Fatalf("volume = %+v", v)
	}
	if v.ObservedAt == nil || !v.ObservedAt.Equal(published) || v.Source != "binance_public" {
		t.Errorf("observed %v source %v, want the last bar's close and its source", v.ObservedAt, v.Source)
	}
	raw, _ := json.Marshal(s)
	if got := Buckets(raw, "live")["volume"]; got != "above_avg" {
		t.Errorf("volume bucket = %s", got)
	}
	below := build(t, Builder{Bars: barsFn(bars21(func(i int) string {
		if i == 20 {
			return "50"
		}
		return "100"
	}), nil)})
	raw, _ = json.Marshal(below)
	if got := Buckets(raw, "retro")["volume"]; got != "below_avg" {
		t.Errorf("volume bucket = %s, want below_avg", got)
	}
}

func TestVolumeIsUnavailableWhenTheBarsCannotSupportIt(t *testing.T) {
	flat := func(int) string { return "100" }
	partial := bars21(flat)
	partial[5].Partial = true
	gap := bars21(flat)
	gap[10].OpenAt = gap[10].OpenAt.Add(time.Hour)
	stale := bars21(flat)
	for i := range stale {
		stale[i].OpenAt, stale[i].CloseAt = stale[i].OpenAt.Add(-3*time.Hour), stale[i].CloseAt.Add(-3*time.Hour)
	}
	for name, tc := range map[string]struct {
		b      Builder
		reason string
	}{
		"no reader":    {Builder{}, ReasonNoBars},
		"read failed":  {Builder{Bars: barsFn(nil, errors.New("boom"))}, ReasonNoBars},
		"too few":      {Builder{Bars: barsFn(bars21(flat)[:10], nil)}, ReasonFewBars},
		"partial bar":  {Builder{Bars: barsFn(partial, nil)}, ReasonPartialBar},
		"gap":          {Builder{Bars: barsFn(gap, nil)}, ReasonNoBars},
		"stale":        {Builder{Bars: barsFn(stale, nil)}, ReasonStaleBar},
		"zero average": {Builder{Bars: barsFn(bars21(func(i int) string { return "0" }), nil)}, ReasonZeroAverage},
	} {
		if got := build(t, tc.b).Volume; got.Unavailable != tc.reason || len(got.Value) != 0 {
			t.Errorf("%s: %+v, want unavailable %s", name, got, tc.reason)
		}
	}
}

func TestUnreadableSnapshotBucketsAsNa(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`not json`), json.RawMessage(`{}`)} {
		if b := Buckets(raw, "live"); b["funding"] != "na" || b["volume"] != "na" {
			t.Errorf("Buckets(%q) = %v", raw, b)
		}
	}
}

func TestStockPlanContext(t *testing.T) {
	// Before Monday's daily end, Friday is still the latest closed session.
	monday := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	for _, symbol := range []string{"KRX:005930", "NYSE:BRK.B"} {
		p := plan()
		p.Symbol, p.TF, p.PublishedAt = symbol, "1d", monday
		market := "kr"
		if symbol == "NYSE:BRK.B" {
			market = "us"
		}
		var bars []Bar
		for end := chartseries.DailyEndAfter(market, monday.AddDate(0, 0, -50)); end.Before(monday); end = chartseries.DailyEndAfter(market, end) {
			bars = append(bars, Bar{OpenAt: end.Truncate(24 * time.Hour), CloseAt: end, Volume: "100", Source: "stored"})
		}
		bars[len(bars)-1].Volume = "150"
		for _, tc := range []struct {
			name string
			bars []Bar
			at   time.Time
			want string
		}{
			{"weekend", bars, monday, ""},
			{"gap", append(append([]Bar{}, bars[:len(bars)-5]...), bars[len(bars)-4:]...), monday, ReasonNoBars},
			{"stale", bars, chartseries.DailyEndAfter(market, monday), ReasonStaleBar},
		} {
			api := &fakeContext{err: errors.New("unavailable")}
			b := Builder{Context: api, Bars: barsFn(tc.bars, nil)}
			p.PublishedAt = tc.at
			raw, err := b.Build(context.Background(), p)
			var snap Snapshot
			if err != nil || json.Unmarshal(raw, &snap) != nil {
				t.Fatalf("%s: %s %v", symbol, raw, err)
			}
			if snap.Volume.Unavailable != tc.want || (tc.want == "" && snap.Volume.Value["ratio"] != "1.500000") {
				t.Errorf("%s %s: %+v", symbol, tc.name, snap.Volume)
			}
			if market == "kr" && (api.invoked != 1 || api.market != "kr" || api.symbol != "005930" || snap.FundingRate.Unavailable != ReasonAPIUnavailable) {
				t.Errorf("kr: %+v %+v", api, snap)
			}
			if market == "us" && (api.invoked != 0 || snap.FundingRate.Unavailable != ReasonAPIMissing) {
				t.Errorf("us: %+v %+v", api, snap)
			}
		}
	}
}
