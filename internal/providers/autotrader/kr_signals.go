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
	q := url.Values{"date": {day}, "limit": {strconv.Itoa(KRSignalsPageSize)}, "offset": {strconv.Itoa(offset)}}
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
