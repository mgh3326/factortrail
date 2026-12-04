package autotrader

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	collectionStatusTokenHeader = "X-Collection-Status-Token"
	collectionStatusPath        = "/trading/api/collection-status"
)

// CollectionStatusReader reads AT's read-only collector inventory projection.
type CollectionStatusReader struct {
	base, token string
	client      *http.Client
}

type CollectionStatus struct {
	AsOf       time.Time                   `json:"as_of"`
	Collectors []CollectionStatusCollector `json:"collectors"`
}

type CollectionStatusCollector struct {
	Job            string                           `json:"job"`
	Verdict        string                           `json:"verdict"`
	Consumers      []CollectionStatusConsumer       `json:"consumers"`
	Tables         []CollectionStatusTable          `json:"tables"`
	LastUse        map[string]CollectionConsumerUse `json:"last_use"`
	OnDemand       *CollectionOnDemand              `json:"on_demand"`
	RunCount       *int                             `json:"run_count"`
	RunCountReason string                           `json:"run_count_reason"`
}

type CollectionStatusConsumer struct {
	Kind         string `json:"kind"`
	EvidencePath string `json:"evidence_path"`
}

type CollectionStatusTable struct {
	Name      string     `json:"name"`
	Timestamp *string    `json:"timestamp"`
	Freshness string     `json:"freshness"`
	Reason    *string    `json:"reason"`
	LatestAt  *time.Time `json:"latest_at"`
	Rows1D    *int       `json:"rows_1d"`
	Rows7D    *int       `json:"rows_7d"`
}

type CollectionConsumerUse struct {
	State      string     `json:"state"`
	LastUsedAt *time.Time `json:"last_used_at"`
	Reason     *string    `json:"reason"`
}

type CollectionOnDemand struct {
	Window       string  `json:"window"`
	Date         string  `json:"date"`
	Count        *int    `json:"count"`
	Filled       *int    `json:"filled"`
	Failed       *int    `json:"failed"`
	P50LatencyMS *int    `json:"p50_latency_ms"`
	P95LatencyMS *int    `json:"p95_latency_ms"`
	Reason       *string `json:"reason"`
}

func NewCollectionStatusReader(base, token string) (*CollectionStatusReader, error) {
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
		return nil, errors.New("invalid FACTORTRAIL_COLLECTION_STATUS_TOKEN")
	}
	return &CollectionStatusReader{base: origin, token: token, client: readHTTPClient(nil)}, nil
}

func (s *CollectionStatusReader) Read(ctx context.Context) (CollectionStatus, error) {
	var status CollectionStatus
	body, err := readResponse(ctx, 4*time.Second, DefaultMaxResponseBytes, func(ctx context.Context) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+collectionStatusPath, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set(collectionStatusTokenHeader, s.token)
		req.Header.Set("Accept", "application/json")
		return s.client.Do(req)
	})
	if err != nil {
		return status, err
	}
	if err := json.Unmarshal(body, &status); err != nil || status.Collectors == nil {
		return CollectionStatus{}, scoringSchemaError()
	}
	return status, nil
}
