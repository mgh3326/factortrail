package autotrader

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	krMarketSnapshotPath        = "/trading/api/market-snapshot/kr"
	krScreenerPrefix            = "/trading/api/kr-screener"
	krOnDemandStatusPath        = krScreenerPrefix + "/run-status"
	krScoringTokenHeader        = "X-Candidate-Scoring-Read-Token"
	benchmarkCaptureTokenHeader = "X-Benchmark-Capture-Token"
	benchmarkPrefix             = "/trading/api/benchmarks"
	krSnapshotTimeout           = 3 * time.Minute
	krResearchTimeout           = 30 * time.Second
)

// KRMarketSnapshot is the latest whole-market snapshot and its pre-ranked slices.
type KRMarketSnapshot struct {
	SnapshotID      string                     `json:"snapshot_id"`
	FirstReceivedAt time.Time                  `json:"first_received_at"`
	PublishedAt     time.Time                  `json:"published_at"`
	ProviderTimeMin time.Time                  `json:"provider_time_min"`
	ProviderTimeMax time.Time                  `json:"provider_time_max"`
	Source          string                     `json:"source"`
	RowCount        int                        `json:"row_count"`
	MarketStatus    map[string]json.RawMessage `json:"market_status"`
	TopGainers      []KRMarketRankingRow       `json:"top_gainers"`
	TopLosers       []KRMarketRankingRow       `json:"top_losers"`
	TopTradingValue []KRMarketRankingRow       `json:"top_trading_value"`
}

// KRMarketRankingRow is one entry in an AT-provided snapshot ranking.
type KRMarketRankingRow struct {
	Market                     string      `json:"market"`
	Symbol                     string      `json:"symbol"`
	Name                       string      `json:"name"`
	Price                      json.Number `json:"price"`
	PriceChange                json.Number `json:"price_change"`
	ChangeRatePct              json.Number `json:"change_rate_pct"`
	AccumulatedVolume          json.Number `json:"accumulated_volume"`
	AccumulatedTradingValueKRW json.Number `json:"accumulated_trading_value_krw"`
	MarketCapKRW               json.Number `json:"market_cap_krw"`
	ProviderTime               time.Time   `json:"provider_time"`
}

// KRScreenerCatalog contains the versioned preset descriptions exposed by AT.
type KRScreenerCatalog struct {
	SchemaVersion string                       `json:"schema_version"`
	Presets       []map[string]json.RawMessage `json:"presets"`
}

// KRRunReceipt is the registration and poll state for one on-demand run.
type KRRunReceipt struct {
	RunID             string          `json:"run_id"`
	StoredRunID       json.RawMessage `json:"stored_run_id"`
	Status            string          `json:"status"`
	Producer          string          `json:"producer"`
	DefinitionVersion json.RawMessage `json:"definition_version"`
	SessionDate       string          `json:"session_date"`
	Cutoff            *time.Time      `json:"cutoff"`
	ComputedAt        *time.Time      `json:"computed_at"`
	UnavailableReason string          `json:"unavailable_reason"`
	PollURL           string          `json:"poll_url"`
	InputFreshness    json.RawMessage `json:"input_freshness"`
}

type KRRunReceiptList struct {
	Runs []KRRunReceipt `json:"runs"`
}

// KRScreenerRuns is the stored result for one preset and session date.
type KRScreenerRuns struct {
	SchemaVersion  string            `json:"schema_version"`
	Preset         string            `json:"preset"`
	SessionDate    string            `json:"session_date"`
	Runs           []json.RawMessage `json:"runs"`
	InputFreshness json.RawMessage   `json:"input_freshness"`
}

// KRGrades is the stored grade run for one session date.
type KRGrades struct {
	SchemaVersion  string          `json:"schema_version"`
	SessionDate    string          `json:"session_date"`
	Run            json.RawMessage `json:"run"`
	InputFreshness json.RawMessage `json:"input_freshness"`
}

// KRMarketTemperatures contains stored temperature sessions.
type KRMarketTemperatures struct {
	SchemaVersion string            `json:"schema_version"`
	Sessions      []json.RawMessage `json:"sessions"`
}

type KRTechnicalRatingRow struct {
	Symbol      string      `json:"symbol"`
	Listing     string      `json:"listing"`
	RatingAll   json.Number `json:"rating_all"`
	RatingMA    json.Number `json:"rating_ma"`
	RatingOther json.Number `json:"rating_other"`
}

type KRTechnicalRatings struct {
	SchemaVersion string                 `json:"schema_version"`
	Ratings       []KRTechnicalRatingRow `json:"ratings"`
}

// KRBenchmarkRun is the capture receipt returned by AT's benchmark API.
type KRBenchmarkRun struct {
	RunID         string `json:"run_id"`
	Status        string `json:"status"`
	FailureReason string `json:"failure_reason"`
	Session       string `json:"session"`
	Preset        string `json:"preset"`
}

// KRBenchmarkComparison is the same-session membership comparison from AT.
type KRBenchmarkComparison struct {
	Provider               string   `json:"provider"`
	Preset                 string   `json:"preset"`
	SessionDate            string   `json:"session_date"`
	Market                 string   `json:"market"`
	BenchmarkRunID         string   `json:"benchmark_run_id"`
	BenchmarkStatus        string   `json:"benchmark_status"`
	BenchmarkFailureReason string   `json:"benchmark_failure_reason"`
	BenchmarkTotal         *int     `json:"benchmark_total"`
	BenchmarkObserved      int      `json:"benchmark_observed"`
	BenchmarkComparable    *int     `json:"benchmark_comparable_observed"`
	BenchmarkTruncated     bool     `json:"benchmark_truncated"`
	OursRunID              *string  `json:"ours_run_id"`
	OursMissingMetrics     []string `json:"ours_missing_metrics"`
	Status                 string   `json:"status"`
	OverlapAt10            *int     `json:"overlap_at_10"`
	OverlapAll             *int     `json:"overlap_all"`
	OursOnly               []string `json:"ours_only"`
	TheirsOnly             []struct {
		Symbol string  `json:"symbol"`
		Reason *string `json:"reason"`
	} `json:"theirs_only"`
}

// KRResearch requests and reads the on-demand KR endpoints from the board.
// Snapshot reads use the research-minutes gate; all other calls use the
// candidate-scoring gate. Tokens stay server-side.
type KRResearch struct {
	base, scoringToken, minutesToken, benchmarkCaptureToken string
	client                                                  *http.Client
}

func NewKRResearch(base, scoringToken, minutesToken string, benchmarkCaptureToken ...string) (*KRResearch, error) {
	origin, err := parseBaseURL(base)
	if err != nil {
		return nil, errors.New("invalid FACTORTRAIL_SCORING_BASE_URL")
	}
	u, _ := url.Parse(origin)
	if u.Path != "" || strings.Contains(base, "#") {
		return nil, errors.New("FACTORTRAIL_SCORING_BASE_URL must be an origin")
	}
	captureToken := ""
	if len(benchmarkCaptureToken) > 0 {
		captureToken = strings.TrimSpace(benchmarkCaptureToken[0])
	}
	return &KRResearch{base: origin, scoringToken: scoringToken, minutesToken: minutesToken, benchmarkCaptureToken: captureToken, client: readHTTPClient(nil)}, nil
}

// CaptureBenchmark stores a requested Quantus or TradingView sample in AT.
func (c *KRResearch) CaptureBenchmark(ctx context.Context, provider, preset, day string) (KRBenchmarkRun, error) {
	var out KRBenchmarkRun
	if !validKRDate(day) || preset == "" {
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	path := ""
	switch provider {
	case "quantus_signals":
		if preset != "high52" && preset != "vol" && preset != "rs" {
			return out, &CallError{Code: ErrorCodeValidationError}
		}
		path = benchmarkPrefix + "/quantus_signals/runs"
	case "quantus_screener":
		path = benchmarkPrefix + "/quantus_screener/runs"
	case "tradingview_screener":
		path = benchmarkPrefix + "/tradingview_screener/runs"
	default:
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	if c.benchmarkCaptureToken == "" {
		return out, &CallError{Code: ErrorCodeAuthMissing}
	}
	body := map[string]any{"run": true, "date": day, "preset": preset}
	err := c.callWithAuth(ctx, http.MethodPost, path, nil, body, benchmarkCaptureTokenHeader, c.benchmarkCaptureToken, krResearchTimeout, &out)
	if err == nil && out.Status == "" {
		err = &CallError{Code: ErrorCodeSchemaMismatch}
	}
	return out, err
}

// CompareBenchmark reads AT's latest captured benchmark against its KR run.
func (c *KRResearch) CompareBenchmark(ctx context.Context, provider, preset, day string) (KRBenchmarkComparison, error) {
	var out KRBenchmarkComparison
	if !validKRDate(day) || preset == "" || (provider != "quantus_signals" && provider != "quantus_screener" && provider != "tradingview_screener") {
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	query := url.Values{"provider": {provider}, "preset": {preset}, "date": {day}}
	err := c.call(ctx, http.MethodGet, benchmarkPrefix+"/compare", query, nil, true, krResearchTimeout, &out)
	if err == nil && (out.Provider != provider || out.Preset != preset || out.SessionDate != day || out.BenchmarkRunID == "") {
		err = &CallError{Code: ErrorCodeSchemaMismatch}
	}
	return out, err
}

func (c *KRResearch) MarketSnapshot(ctx context.Context, limit int) (KRMarketSnapshot, error) {
	var out KRMarketSnapshot
	if limit < 1 || limit > 100 {
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	err := c.call(ctx, http.MethodGet, krMarketSnapshotPath, url.Values{"limit": {strconv.Itoa(limit)}}, nil, false, krSnapshotTimeout, &out)
	if err == nil && (out.SnapshotID == "" || out.Source == "" || out.RowCount < 0 || out.TopGainers == nil || out.TopLosers == nil || out.TopTradingValue == nil) {
		err = &CallError{Code: ErrorCodeSchemaMismatch}
	}
	return out, err
}

func (c *KRResearch) ScreenerPresets(ctx context.Context) (KRScreenerCatalog, error) {
	var out KRScreenerCatalog
	err := c.call(ctx, http.MethodGet, krScreenerPrefix+"/presets", nil, nil, true, krResearchTimeout, &out)
	if err == nil && (out.SchemaVersion != "kr-screener/v1" || out.Presets == nil) {
		err = &CallError{Code: ErrorCodeSchemaMismatch}
	}
	return out, err
}

func (c *KRResearch) ScreenerRuns(ctx context.Context, preset, day string) (KRScreenerRuns, error) {
	var out KRScreenerRuns
	if preset == "" || !validKRDate(day) {
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	err := c.call(ctx, http.MethodGet, krScreenerPrefix+"/runs", url.Values{"preset": {preset}, "date": {day}}, nil, true, krResearchTimeout, &out)
	if err == nil && (out.SchemaVersion != "kr-screener/v1" || out.Preset != preset || out.SessionDate != day || out.Runs == nil) {
		err = &CallError{Code: ErrorCodeSchemaMismatch}
	}
	return out, err
}

func (c *KRResearch) Grades(ctx context.Context, day string) (KRGrades, error) {
	var out KRGrades
	if !validKRDate(day) {
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	err := c.call(ctx, http.MethodGet, krScreenerPrefix+"/grades", url.Values{"date": {day}}, nil, true, krResearchTimeout, &out)
	if err == nil && (out.SchemaVersion != "kr-grades/v1" || out.SessionDate != day) {
		err = &CallError{Code: ErrorCodeSchemaMismatch}
	}
	return out, err
}

func (c *KRResearch) MarketTemperatures(ctx context.Context, from, to string) (KRMarketTemperatures, error) {
	var out KRMarketTemperatures
	if !validKRDate(from) || !validKRDate(to) || from > to {
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	err := c.call(ctx, http.MethodGet, "/trading/api/kr-market-temperature", url.Values{"from": {from}, "to": {to}}, nil, true, krResearchTimeout, &out)
	if err == nil && (out.SchemaVersion != "kr-market-temperature/v1" || out.Sessions == nil) {
		err = &CallError{Code: ErrorCodeSchemaMismatch}
	}
	return out, err
}

func (c *KRResearch) TechnicalRatings(ctx context.Context, day string) (KRTechnicalRatings, error) {
	var out KRTechnicalRatings
	if !validKRDate(day) {
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	err := c.call(ctx, http.MethodGet, "/trading/api/technical-rating", url.Values{"market": {"kr"}, "date": {day}}, nil, true, krResearchTimeout, &out)
	if err == nil && (out.SchemaVersion == "" || out.Ratings == nil) {
		err = &CallError{Code: ErrorCodeSchemaMismatch}
	}
	return out, err
}

func (c *KRResearch) RequestRun(ctx context.Context, path string, request map[string]any) (KRRunReceiptList, error) {
	var out KRRunReceiptList
	if path != krScreenerPrefix+"/runs" && path != krScreenerPrefix+"/grades" && path != "/trading/api/kr-market-temperature" && path != "/trading/api/technical-rating" {
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	if request["run"] != true {
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	err := c.call(ctx, http.MethodPost, path, nil, request, true, krResearchTimeout, &out)
	if err == nil && out.Runs == nil {
		err = &CallError{Code: ErrorCodeSchemaMismatch}
	}
	return out, err
}

func (c *KRResearch) RunStatus(ctx context.Context, runID string) (KRRunReceipt, error) {
	var out KRRunReceipt
	if !ValidRunID(runID) {
		return out, &CallError{Code: ErrorCodeValidationError}
	}
	err := c.call(ctx, http.MethodGet, krOnDemandStatusPath, url.Values{"run_id": {runID}}, nil, true, krResearchTimeout, &out)
	if err == nil && out.RunID != runID {
		err = &CallError{Code: ErrorCodeSchemaMismatch}
	}
	return out, err
}

func (c *KRResearch) call(ctx context.Context, method, path string, query url.Values, body any, scoring bool, timeout time.Duration, dest any) error {
	token := c.minutesToken
	header := "X-Research-Minutes-Ingest-Token"
	if scoring {
		token, header = c.scoringToken, krScoringTokenHeader
	}
	return c.callWithAuth(ctx, method, path, query, body, header, token, timeout, dest)
}

func (c *KRResearch) callWithAuth(ctx context.Context, method, path string, query url.Values, body any, header, token string, timeout time.Duration, dest any) error {
	if token == "" {
		return &CallError{Code: ErrorCodeAuthMissing}
	}
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return &CallError{Code: ErrorCodeValidationError}
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(callCtx, method, target, bytes.NewReader(payload))
	if err != nil {
		return &CallError{Code: ErrorCodeValidationError}
	}
	req.Header.Set(header, token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return transportError(callCtx, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, DefaultMaxResponseBytes+1))
	if err != nil {
		return transportError(callCtx, err)
	}
	if int64(len(raw)) > DefaultMaxResponseBytes {
		return &CallError{Code: ErrorCodeUpstreamUnavailable, Status: resp.StatusCode}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		callErr := statusError(resp.StatusCode, raw)
		if path == benchmarkPrefix+"/compare" && resp.StatusCode == http.StatusConflict {
			reason := strings.TrimSpace(string(raw))
			var detail struct {
				Detail string `json:"detail"`
			}
			if json.Unmarshal(raw, &detail) == nil && detail.Detail != "" {
				reason = detail.Detail
			}
			if reason == "session_mismatch" || reason == "benchmark_session_unavailable" {
				callErr.Reason = reason
			}
		}
		return callErr
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(dest); err != nil {
		return &CallError{Code: ErrorCodeSchemaMismatch, Status: resp.StatusCode}
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return &CallError{Code: ErrorCodeSchemaMismatch, Status: resp.StatusCode}
	}
	return nil
}

func validKRDate(value string) bool {
	parsed, err := time.Parse(time.DateOnly, value)
	return err == nil && parsed.Format(time.DateOnly) == value
}
