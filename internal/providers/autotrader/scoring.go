package autotrader

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	scoringTokenHeader = "X-Candidate-Scoring-Read-Token"
	scoringRunsPath    = "/trading/api/candidate-scoring/runs"
)

// These are the only upstream paths admitted by the scoring client.
var scoringReadPaths = map[string]bool{
	scoringRunsPath:                                true,
	scoringRunsPath + "/{run_id}":                  true,
	scoringRunsPath + "/{run_id}/symbols/{symbol}": true,
	krSwingSignalsPath:                             true,
	krSignalsPath:                                  true,
}

var runIDPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func ValidRunID(id string) bool { return runIDPattern.MatchString(id) }

func ValidMarket(market string) bool {
	switch market {
	case "kr", "us", "upbit", "binance":
		return true
	}
	return false
}

func ValidSymbol(symbol string) bool {
	return symbol != "" && symbol != "." && symbol != ".." &&
		utf8.ValidString(symbol) && utf8.RuneCountInString(symbol) <= 64 &&
		!strings.ContainsAny(symbol, `/\`) && strings.IndexFunc(symbol, unicode.IsControl) < 0
}

// Scoring reads stored candidate-scoring v1 runs and symbol evidence.
type Scoring struct {
	base, token string
	client      *http.Client
}

func NewScoring(base, token string) (*Scoring, error) {
	origin, err := parseBaseURL(base)
	if err != nil {
		return nil, errors.New("invalid FACTORTRAIL_SCORING_BASE_URL")
	}
	u, _ := url.Parse(origin)
	if u.Path != "" || strings.Contains(base, "#") {
		return nil, errors.New("FACTORTRAIL_SCORING_BASE_URL must be an origin")
	}
	if len(token) == 0 || len(token) > maxTokenFileBytes ||
		strings.IndexFunc(token, func(r rune) bool { return r < 0x21 || r > 0x7e }) >= 0 {
		return nil, errors.New("invalid FACTORTRAIL_SCORING_READ_TOKEN")
	}
	return &Scoring{base: origin, token: token, client: readHTTPClient(nil)}, nil
}

func (s *Scoring) Runs(ctx context.Context, market string) ([]ScoringRunSummary, error) {
	return s.runs(ctx, market, 100)
}

// LatestRun returns up to one stored run from the existing runs list.
func (s *Scoring) LatestRun(ctx context.Context, market string) ([]ScoringRunSummary, error) {
	return s.runs(ctx, market, 1)
}

func (s *Scoring) runs(ctx context.Context, market string, limit int) ([]ScoringRunSummary, error) {
	if !ValidMarket(market) {
		return nil, &CallError{Code: ErrorCodeValidationError}
	}
	var page struct {
		Runs []ScoringRunSummary `json:"runs"`
	}
	err := s.get(ctx, scoringRunsPath, "", "", url.Values{"market": {market}, "limit": {strconv.Itoa(limit)}}, &page)
	if err != nil {
		return nil, err
	}
	if page.Runs == nil || len(page.Runs) > limit {
		return nil, scoringSchemaError()
	}
	for _, run := range page.Runs {
		if !run.valid() || run.Market != market {
			return nil, scoringSchemaError()
		}
	}
	return page.Runs, nil
}

func (s *Scoring) Run(ctx context.Context, market, id string) (ScoringRun, error) {
	var run ScoringRun
	if !ValidMarket(market) {
		return run, &CallError{Code: ErrorCodeValidationError}
	}
	err := s.get(ctx, scoringRunsPath+"/{run_id}", id, "", nil, &run)
	return validateScoringRun(run, err, market, id)
}

func (s *Scoring) Symbol(ctx context.Context, market, id, symbol string) (ScoringRun, error) {
	var run ScoringRun
	if !ValidMarket(market) || !ValidSymbol(symbol) {
		return run, &CallError{Code: ErrorCodeValidationError}
	}
	err := s.get(ctx, scoringRunsPath+"/{run_id}/symbols/{symbol}", id, symbol, nil, &run)
	if err == nil && run.Symbol != symbol {
		err = scoringSchemaError()
	}
	return validateScoringRun(run, err, market, id)
}

func (s *Scoring) get(ctx context.Context, pattern, id, symbol string, query url.Values, dest any) error {
	if !scoringReadPaths[pattern] || (strings.Contains(pattern, "{run_id}") && !ValidRunID(id)) {
		return &CallError{Code: ErrorCodeValidationError}
	}
	path := strings.NewReplacer("{run_id}", id, "{symbol}", url.PathEscape(symbol)).Replace(pattern)
	target := s.base + path
	if len(query) != 0 {
		target += "?" + query.Encode()
	}
	body, err := readResponse(ctx, 12*time.Second, DefaultMaxResponseBytes, func(ctx context.Context) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set(scoringTokenHeader, s.token)
		req.Header.Set("Accept", "application/json")
		return s.client.Do(req)
	})
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, dest); err != nil {
		return scoringSchemaError()
	}
	return nil
}

func scoringSchemaError() error {
	return &CallError{Code: ErrorCodeSchemaMismatch, Status: http.StatusOK}
}
