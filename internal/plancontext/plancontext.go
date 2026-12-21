// Package plancontext builds the context snapshot stored with a trade plan
// (hk 8845): what was known at published_at, each value with its source, its
// event time and the time it was first received, or the reason it is
// unavailable. A missing value is never filled with zero.
//
// Point-in-time rule: a value counts as known at published_at only when its
// event time and its first-received time are both at or before it. AT's
// market-context API (hk 8849) marks the items it first received later as
// backfilled; this package checks the times itself as well. A backfilled item
// stays in the snapshot, labelled, and never feeds a live plan's buckets.
package plancontext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"time"

	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// Version is the snapshot layout version.
const Version = 1

// Closed reasons of an unavailable part, besides AT's own reason vocabulary.
const (
	ReasonAPIMissing     = "api_missing"     // AT does not serve the endpoint, or it is not configured here
	ReasonAPIUnavailable = "api_unavailable" // AT answered with an error
	ReasonNoBars         = "bars_unavailable"
	ReasonFewBars        = "fewer_than_21_bars"
	ReasonPartialBar     = "partial_bar"
	ReasonStaleBar       = "last_bar_not_adjacent"
	ReasonZeroAverage    = "zero_average_volume"
	ReasonNoUsableItem   = "no_usable_item"
	ReasonNotInAPI       = "not_in_market_context_api" // temperature has no part in hk 8849's response
)

// Part is one value of the snapshot. Unavailable holds the reason when there
// is no value; every other field is then empty.
type Part struct {
	Unavailable string `json:"unavailable,omitempty"`
	// Status is AT's status for an API part (ok, fetched, backfilled) or ok for a bar-derived one.
	Status          string            `json:"status,omitempty"`
	Source          any               `json:"source,omitempty"`
	ObservedAt      *time.Time        `json:"observed_at,omitempty"`
	FirstReceivedAt *time.Time        `json:"first_received_at,omitempty"`
	Backfilled      bool              `json:"backfilled,omitempty"`
	Value           map[string]string `json:"value,omitempty"`
	Note            string            `json:"note,omitempty"`
	Items           []map[string]any  `json:"items,omitempty"`
	ProviderCalls   int               `json:"provider_calls,omitempty"`
}

// Snapshot is the jsonb stored with a plan.
type Snapshot struct {
	Version     int       `json:"version"`
	AsOf        time.Time `json:"as_of"`
	CapturedAt  time.Time `json:"captured_at"`
	Volume      Part      `json:"volume"`
	FundingRate Part      `json:"funding_rate"`
	// OpenInterest carries the change across the items AT returned.
	OpenInterest       Part `json:"open_interest"`
	SymbolInvestorFlow Part `json:"symbol_investor_flow"`
	MarketInvestorFlow Part `json:"market_investor_flow"`
	ProgramTrading     Part `json:"program_trading"`
	ShortCredit        Part `json:"short_credit"`
	MarketTemperature  Part `json:"market_temperature"`
}

// RetryableBarError marks incomplete evidence that must escape Build while
// its context is still live, so a mutation boundary (trade_plan_record) can
// refuse to store a degraded snapshot when a retry may still be recorded.
// Once the build deadline has expired the volume part is stored unavailable
// instead; permanent source errors keep the same unavailable part.
type RetryableBarError struct{ Err error }

func (e *RetryableBarError) Error() string { return e.Err.Error() }

func (e *RetryableBarError) Unwrap() error { return e.Err }

// Bar is one closed bar with its traded volume, a decimal string.
type Bar struct {
	OpenAt, CloseAt time.Time
	Volume          string
	Partial         bool
	Source          string
}

// Bars returns the last count closed bars of the symbol at or before cutoff,
// oldest first.
type Bars func(ctx context.Context, sym predictionscore.Symbol, tf string, cutoff time.Time, count int) ([]Bar, error)

// MarketContext is AT's point-in-time context read.
type MarketContext interface {
	MarketContext(ctx context.Context, market, symbol string, asOf time.Time) (autotrader.MarketContext, error)
}

// Builder computes snapshots. A nil Bars or Context leaves its parts unavailable.
type Builder struct {
	Bars    Bars
	Context MarketContext
	Now     func() time.Time
}

// Build returns the snapshot of plan p as raw JSON.
func (b Builder) Build(ctx context.Context, p predictions.TradePlan) (json.RawMessage, error) {
	return b.BuildWithBarRetry(ctx, p, true)
}

// BuildWithBarRetry returns the snapshot of plan p; when allowRetry is false
// (the live record window is already closed), typed bar retry errors become
// an unavailable volume part so the plan can still be recorded.
func (b Builder) BuildWithBarRetry(ctx context.Context, p predictions.TradePlan, allowRetry bool) (json.RawMessage, error) {
	now := time.Now
	if b.Now != nil {
		now = b.Now
	}
	sym, err := predictionscore.ParseSymbol(p.Symbol)
	if err != nil {
		return nil, err
	}
	s := Snapshot{Version: Version, AsOf: p.PublishedAt.UTC(), CapturedAt: now().UTC()}
	volume, err := b.volume(ctx, sym, p.TF, p.PublishedAt.UTC(), allowRetry)
	if err != nil {
		return nil, err
	}
	s.Volume = volume
	s.MarketTemperature = Part{Unavailable: ReasonNotInAPI}
	api := b.apiParts(ctx, sym, p.PublishedAt.UTC())
	s.FundingRate, s.OpenInterest = api.funding, api.openInterest
	s.SymbolInvestorFlow, s.MarketInvestorFlow, s.ProgramTrading, s.ShortCredit = api.symbolFlow, api.marketFlow, api.program, api.shortCredit
	return json.Marshal(s)
}

func (b Builder) volume(ctx context.Context, sym predictionscore.Symbol, tf string, asOf time.Time, allowRetry bool) (Part, error) {
	if b.Bars == nil {
		return Part{Unavailable: ReasonNoBars}, nil
	}
	bars, err := b.Bars(ctx, sym, tf, asOf, 21)
	if err != nil {
		if ctx.Err() != nil || !allowRetry {
			return Part{Unavailable: ReasonNoBars}, nil
		}
		var retry *RetryableBarError
		if errors.As(err, &retry) {
			return Part{}, retry
		}
		return Part{Unavailable: ReasonNoBars}, nil
	}
	if len(bars) == 0 {
		return Part{Unavailable: ReasonNoBars}, nil
	}
	if len(bars) < 21 {
		return Part{Unavailable: ReasonFewBars}, nil
	}
	bars = bars[len(bars)-21:]
	last := bars[20]
	step := predictions.Timeframes[tf]
	if asOf.Sub(last.CloseAt) >= step {
		return Part{Unavailable: ReasonStaleBar}, nil
	}
	sum := new(big.Rat)
	for i, bar := range bars {
		if bar.Partial {
			return Part{Unavailable: ReasonPartialBar}, nil
		}
		if i > 0 && !bar.OpenAt.Equal(bars[i-1].OpenAt.Add(step)) {
			return Part{Unavailable: ReasonNoBars}, nil
		}
		v, ok := new(big.Rat).SetString(bar.Volume)
		if !ok || v.Sign() < 0 {
			return Part{Unavailable: ReasonNoBars}, nil
		}
		if i < 20 {
			sum.Add(sum, v)
		}
	}
	avg := new(big.Rat).Quo(sum, big.NewRat(20, 1))
	if avg.Sign() == 0 {
		return Part{Unavailable: ReasonZeroAverage}, nil
	}
	lastV, _ := new(big.Rat).SetString(last.Volume)
	closeAt := last.CloseAt.UTC()
	return Part{
		Status: "ok", Source: last.Source, ObservedAt: &closeAt,
		Note: "exchange bar, known at its close; avg_20 is the 20 closed bars before it",
		Value: map[string]string{
			"last_volume": last.Volume, "avg_20": avg.FloatString(8),
			"ratio": new(big.Rat).Quo(lastV, avg).FloatString(6), "bar_open_at": last.OpenAt.UTC().Format(time.RFC3339),
		},
	}, nil
}

type apiResult struct {
	funding, openInterest, symbolFlow, marketFlow, program, shortCredit Part
}

func (b Builder) apiParts(ctx context.Context, sym predictionscore.Symbol, asOf time.Time) apiResult {
	missing := func(reason string) apiResult {
		p := Part{Unavailable: reason}
		return apiResult{p, p, p, p, p, p}
	}
	if b.Context == nil {
		return missing(ReasonAPIMissing)
	}
	symbol := sym.Ticker
	if sym.Exchange == "UPBIT" {
		symbol = sym.ATSymbol
	}
	mc, err := b.Context.MarketContext(ctx, "crypto", symbol, asOf)
	if err != nil {
		var ce *autotrader.CallError
		if errors.As(err, &ce) && ce.Code == autotrader.ErrorCodeFeatureOff {
			return missing(ReasonAPIMissing)
		}
		return missing(ReasonAPIUnavailable)
	}
	return apiResult{
		funding:      fromAPI(mc.FundingRate, asOf, "funding_rate"),
		openInterest: openInterest(mc.OpenInterest, asOf),
		symbolFlow:   fromAPI(mc.SymbolInvestorFlow, asOf, ""),
		marketFlow:   fromAPI(mc.MarketInvestorFlow, asOf, ""),
		program:      fromAPI(mc.ProgramTrading, asOf, ""),
		shortCredit:  fromAPI(mc.ShortCredit, asOf, ""),
	}
}

type item struct {
	raw        map[string]any
	event      time.Time
	known      time.Time
	backfilled bool
}

func parseTime(v any) (time.Time, bool) {
	s, ok := v.(string)
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	return t.UTC(), err == nil
}

// usable parses AT's items, newest event first, and marks each one known or
// backfilled by its own times as well as by AT's flag. An item without both
// times is dropped: its timing is unknown, which is not the same as known.
func usable(part autotrader.MarketContextPart, asOf time.Time) []item {
	var out []item
	for _, raw := range part.Items {
		event, ok1 := parseTime(raw["event_time"])
		known, ok2 := parseTime(raw["known_at"])
		if !ok1 || !ok2 {
			continue
		}
		flag, _ := raw["backfilled"].(bool)
		it := item{raw: raw, event: event, known: known, backfilled: flag || event.After(asOf) || known.After(asOf)}
		it.raw["backfilled"] = it.backfilled
		out = append(out, it)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].event.After(out[j].event) })
	return out
}

// fromAPI converts one AT part. valueKey, when set, is the item field copied
// to Value from the newest item.
func fromAPI(part autotrader.MarketContextPart, asOf time.Time, valueKey string) Part {
	switch part.Status {
	case "ok", "fetched", "backfilled":
	case "not_available":
		return Part{Unavailable: "at_" + nonEmpty(part.Reason, "not_available")}
	default:
		return Part{Unavailable: nonEmpty(part.Reason, nonEmpty(part.Status, "part_missing"))}
	}
	items := usable(part, asOf)
	if len(items) == 0 {
		return Part{Unavailable: ReasonNoUsableItem}
	}
	out := Part{Status: part.Status, Source: part.Source, ProviderCalls: part.ProviderCalls}
	for _, it := range items {
		out.Items = append(out.Items, it.raw)
	}
	head, clean := headItem(items)
	out.Backfilled = !clean
	obs, rec := head.event, head.known
	out.ObservedAt, out.FirstReceivedAt = &obs, &rec
	if valueKey != "" {
		if v, ok := head.raw[valueKey]; ok {
			out.Value = map[string]string{valueKey: fmt.Sprint(v)}
		}
	}
	return out
}

// headItem is the newest item known at as_of, or, with none, the newest
// backfilled one. clean reports which.
func headItem(items []item) (item, bool) {
	for _, it := range items {
		if !it.backfilled {
			return it, true
		}
	}
	return items[0], false
}

func openInterest(part autotrader.MarketContextPart, asOf time.Time) Part {
	out := fromAPI(part, asOf, "open_interest")
	if out.Unavailable != "" {
		return out
	}
	items := usable(part, asOf)
	var pool []item
	for _, it := range items {
		if it.backfilled == out.Backfilled {
			pool = append(pool, it)
		}
	}
	if len(pool) == 0 {
		return Part{Unavailable: ReasonNoUsableItem}
	}
	oldest, newest := pool[len(pool)-1], pool[0]
	a, ok1 := new(big.Rat).SetString(fmt.Sprint(oldest.raw["open_interest"]))
	z, ok2 := new(big.Rat).SetString(fmt.Sprint(newest.raw["open_interest"]))
	if out.Value == nil {
		out.Value = map[string]string{}
	}
	switch {
	case len(pool) < 2:
		out.Note = "open interest change needs two items; AT returned one"
	case !ok1 || !ok2 || a.Sign() <= 0:
		out.Note = "open interest values are not usable for a change"
	default:
		out.Value["open_interest_change"] = new(big.Rat).Quo(new(big.Rat).Sub(z, a), a).FloatString(6)
		out.Note = "change from the oldest to the newest item returned"
	}
	return out
}

func nonEmpty(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

// Buckets sorts a stored snapshot into the simple context buckets plans are
// compared by. recordMode is the plan's: a live plan never uses a backfilled
// value (its bucket is na), a retro plan may, labelled with a _backfilled
// suffix. A snapshot that cannot be read gives na everywhere.
func Buckets(raw json.RawMessage, recordMode string) map[string]string {
	out := map[string]string{"funding": "na", "volume": "na"}
	var s Snapshot
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return out
	}
	label := func(p Part, bucket string) string {
		if p.Backfilled {
			if recordMode != predictions.RecordRetro {
				return "na"
			}
			return bucket + "_backfilled"
		}
		return bucket
	}
	if p := s.FundingRate; p.Unavailable == "" {
		if v, ok := new(big.Rat).SetString(p.Value["funding_rate"]); ok {
			if v.Sign() < 0 {
				out["funding"] = label(p, "lt0")
			} else {
				out["funding"] = label(p, "ge0")
			}
		}
	}
	if p := s.Volume; p.Unavailable == "" {
		if v, ok := new(big.Rat).SetString(p.Value["ratio"]); ok {
			if v.Cmp(big.NewRat(1, 1)) < 0 {
				out["volume"] = "below_avg"
			} else {
				out["volume"] = "above_avg"
			}
		}
	}
	return out
}
