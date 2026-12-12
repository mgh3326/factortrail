package autotrader

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	upbitMarketSnapshotPath = "/trading/api/market-snapshot/upbit"
	coinTemperaturePath     = "/trading/api/crypto-market-temperature"
	coinSignalsPath         = "/trading/api/kr-signals"
	coinSignalBasis         = "confirmed"
	coinSignalLimit         = 100
	upbitRankingLimit       = 100
)

// UpbitMarketSnapshot is AT's stored Upbit KRW ticker snapshot in its
// pre-ranked form (hk 8772). Numbers are decimal strings on the wire.
type UpbitMarketSnapshot struct {
	SnapshotID      string        `json:"snapshot_id"`
	FirstReceivedAt time.Time     `json:"first_received_at"`
	PublishedAt     time.Time     `json:"published_at"`
	Rankings        UpbitRankings `json:"rankings"`
}

// UpbitRankings are AT's three pre-ranked slices of one snapshot.
type UpbitRankings struct {
	Gainers     []UpbitRankingRow `json:"gainers"`
	Losers      []UpbitRankingRow `json:"losers"`
	TradedValue []UpbitRankingRow `json:"traded_value"`
}

// UpbitRankingRow is one Upbit KRW market in a ranking. ProviderTime is the
// exchange's trade time; FirstReceivedAt is when AT received the ticker.
type UpbitRankingRow struct {
	Market            string      `json:"market"`
	KoreanName        string      `json:"korean_name"`
	EnglishName       string      `json:"english_name"`
	TradePrice        json.Number `json:"trade_price"`
	SignedChangeRate  json.Number `json:"signed_change_rate"`
	AccTradePrice24h  json.Number `json:"acc_trade_price_24h"`
	AccTradeVolume24h json.Number `json:"acc_trade_volume_24h"`
	ProviderTime      time.Time   `json:"provider_time"`
	FirstReceivedAt   time.Time   `json:"first_received_at"`
}

// CoinTemperatures holds stored crypto-market-temperature/v1 sessions.
type CoinTemperatures struct {
	SchemaVersion string                   `json:"schema_version"`
	Sessions      []CoinTemperatureSession `json:"sessions"`
}

// CoinTemperatureSession is one settled UTC session: five components and their
// equal-weight composite. Null components stay empty.
type CoinTemperatureSession struct {
	SessionDate           string      `json:"session_date"`
	DefinitionVersion     string      `json:"definition_version"`
	LongTrend             json.Number `json:"long_trend"`
	ShortTrend            json.Number `json:"short_trend"`
	RisingShare           json.Number `json:"rising_share"`
	NearHigh              json.Number `json:"near_high"`
	OverheatMinusOversold json.Number `json:"overheat_minus_oversold"`
	Composite             json.Number `json:"composite"`
}

// CoinSignals is the confirmed coin-signals/v1 read for one UTC session.
type CoinSignals struct {
	SchemaVersion string       `json:"schema_version"`
	SessionDate   string       `json:"session_date"`
	Total         int          `json:"total"`
	Signals       []CoinSignal `json:"signals"`
}

// CoinSignal is one confirmed Upbit KRW signal event.
type CoinSignal struct {
	Symbol          string `json:"symbol"`
	Name            string `json:"name"`
	Exchange        string `json:"exchange"`
	Signal          string `json:"signal"`
	Stage           string `json:"stage"`
	FirstCapturedAt string `json:"first_captured_at"`
}

// UpbitMarketSnapshot reads the stored or freshly fetched Upbit ranking with the
// research-minutes gate. AT reuses a publish made within 60 seconds.
func (c *KRResearch) UpbitMarketSnapshot(ctx context.Context, limit int) (UpbitMarketSnapshot, error) {
	var out UpbitMarketSnapshot
	if limit < 1 || limit > upbitRankingLimit {
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	query := url.Values{"limit": {strconv.Itoa(limit)}, "view": {"rankings"}}
	err := c.call(ctx, http.MethodGet, upbitMarketSnapshotPath, query, nil, false, krSnapshotTimeout, &out)
	if err == nil && (out.SnapshotID == "" || out.Rankings.Gainers == nil || out.Rankings.Losers == nil || out.Rankings.TradedValue == nil) {
		err = &CallError{Code: ErrorCodeSchemaMismatch}
	}
	return out, err
}

// CoinMarketTemperatures reads stored coin temperature sessions in [from, to].
func (c *KRResearch) CoinMarketTemperatures(ctx context.Context, from, to string) (CoinTemperatures, error) {
	var out CoinTemperatures
	if !validKRDate(from) || !validKRDate(to) || from > to {
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	err := c.call(ctx, http.MethodGet, coinTemperaturePath, url.Values{"from": {from}, "to": {to}}, nil, true, krResearchTimeout, &out)
	if err == nil && (out.SchemaVersion != "crypto-market-temperature/v1" || out.Sessions == nil) {
		err = &CallError{Code: ErrorCodeSchemaMismatch}
	}
	return out, err
}

// CoinSignals reads the confirmed Upbit KRW signals for one UTC session date.
// Provisional coin signals are refused by AT, so only the confirmed basis is asked.
func (c *KRResearch) CoinSignals(ctx context.Context, day string) (CoinSignals, error) {
	var out CoinSignals
	if !validKRDate(day) {
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	query := url.Values{
		"date":   {day},
		"market": {"coin"},
		"basis":  {coinSignalBasis},
		"limit":  {strconv.Itoa(coinSignalLimit)},
	}
	err := c.call(ctx, http.MethodGet, coinSignalsPath, query, nil, true, krResearchTimeout, &out)
	if err == nil && (out.SchemaVersion != "coin-signals/v1" || out.SessionDate != day || out.Signals == nil) {
		err = &CallError{Code: ErrorCodeSchemaMismatch}
	}
	return out, err
}

// CoinBenchmarkCompare reads AT's same-session comparison of Upbit KRW signals
// against one external coin benchmark. Toss has no coin capture, so only the
// Quantus signal and TradingView screener providers are accepted.
func (c *KRResearch) CoinBenchmarkCompare(ctx context.Context, provider, preset, day string) (KRBenchmarkComparison, error) {
	var out KRBenchmarkComparison
	if !validKRDate(day) || (preset != "high52" && preset != "vol" && preset != "rs") {
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	if provider != "quantus_signals" && provider != "tradingview_screener" {
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	query := url.Values{"market": {"coin"}, "provider": {provider}, "preset": {preset}, "date": {day}}
	err := c.call(ctx, http.MethodGet, benchmarkPrefix+"/compare", query, nil, true, krResearchTimeout, &out)
	if err == nil && (out.Market != "coin" || out.Provider != provider || out.Preset != preset || out.SessionDate != day || out.BenchmarkRunID == "") {
		err = &CallError{Code: ErrorCodeSchemaMismatch}
	}
	return out, err
}
