package autotrader

import (
	"context"
	"net/url"
	"strconv"
	"time"
)

const (
	krSignalsPath     = "/trading/api/kr-signals"
	KRSignalsPageSize = 100
)

type KRSignalPage struct {
	SchemaVersion string              `json:"schema_version"`
	SessionDate   string              `json:"session_date"`
	Run           *KRSignalRun        `json:"run"`
	ScoringRun    *KRSignalScoringRun `json:"candidate_scoring_run"`
	Total         int                 `json:"total"`
	Rows          []KRSignalRow       `json:"signals"`
}

type KRSignalRun struct {
	InputBasisAt    *time.Time `json:"input_basis_at"`
	LastGoodReceipt *time.Time `json:"last_good_receipt_at"`
	// The counts object contains both signal counts and unrelated run metadata.
	Counts struct {
		High52 KRSignalCount `json:"high52"`
		Vol    KRSignalCount `json:"vol"`
		RS     KRSignalCount `json:"rs"`
	} `json:"counts"`
}

type KRSignalCount struct {
	Checked        int            `json:"checked"`
	Signaled       map[string]int `json:"signaled"`
	Undeterminable map[string]int `json:"undeterminable"`
}

type KRSignalScoringRun struct {
	CutoffAt time.Time `json:"cutoff_at"`
}

type KRSignalRow struct {
	Symbol          string         `json:"symbol"`
	Name            string         `json:"name"`
	Signal          string         `json:"signal"`
	Stage           string         `json:"stage"`
	Values          map[string]any `json:"values"`
	FirstCapturedAt time.Time      `json:"first_captured_at"`
	Candidate       struct {
		InLatestRun bool `json:"in_latest_run"`
	} `json:"candidate"`
}

// KRSignals reads one page of confirmed daily signal events and its run metadata.
func (s *Scoring) KRSignals(ctx context.Context, day, signal string, offset int) (KRSignalPage, error) {
	var page KRSignalPage
	q := krSignalsQuery(day, offset)
	if signal != "" {
		q.Set("signal", signal)
	}
	if err := s.get(ctx, krSignalsPath, "", "", q, &page); err != nil {
		return KRSignalPage{}, err
	}
	if page.SchemaVersion != "kr-signals/v1" || page.SessionDate != day || page.Rows == nil ||
		len(page.Rows) > KRSignalsPageSize || page.Total < len(page.Rows) || (page.Run == nil && page.Total != 0) {
		return KRSignalPage{}, scoringSchemaError()
	}
	for _, row := range page.Rows {
		if !ValidSymbol(row.Symbol) || row.FirstCapturedAt.IsZero() || row.Values == nil {
			return KRSignalPage{}, scoringSchemaError()
		}
	}
	return page, nil
}

type KRProvisionalPage struct {
	SchemaVersion string             `json:"schema_version"`
	SessionDate   string             `json:"session_date"`
	Basis         string             `json:"basis"`
	EvaluatedAt   *time.Time         `json:"evaluated_minute"`
	Total         int                `json:"total"`
	Rows          []KRProvisionalRow `json:"signals"`
}

type KRProvisionalRow struct {
	Symbol          string     `json:"symbol"`
	Venue           string     `json:"venue"`
	Status          string     `json:"status"`
	Stage           string     `json:"stage"`
	Reason          string     `json:"reason"`
	BarAt           *time.Time `json:"bar_minute"`
	FirstReceivedAt *time.Time `json:"first_received_at"`
}

func krSignalsQuery(day string, offset int) url.Values {
	return url.Values{"date": {day}, "limit": {strconv.Itoa(KRSignalsPageSize)}, "offset": {strconv.Itoa(offset)}}
}

// KRProvisionalSignals returns nil when the hk 8600 reader ignores the basis
// filter. A confirmed payload from that reader must never be rendered as provisional.
func (s *Scoring) KRProvisionalSignals(ctx context.Context, day string, offset int) (*KRProvisionalPage, error) {
	q := krSignalsQuery(day, offset)
	q.Set("basis", "provisional")
	q.Set("signal", "vol")
	var page KRProvisionalPage
	if err := s.get(ctx, krSignalsPath, "", "", q, &page); err != nil {
		return nil, err
	}
	if page.SchemaVersion != "kr-signals/v1" || page.SessionDate != day || page.Rows == nil {
		return nil, scoringSchemaError()
	}
	if page.Basis == "" {
		return nil, nil
	}
	if page.Basis != "provisional" || len(page.Rows) > KRSignalsPageSize ||
		page.Total < len(page.Rows) || (page.EvaluatedAt == nil && page.Total != 0) {
		return nil, scoringSchemaError()
	}
	for _, row := range page.Rows {
		if !ValidSymbol(row.Symbol) {
			return nil, scoringSchemaError()
		}
	}
	return &page, nil
}
