package autotrader

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrBarWindowIncomplete marks a cutoff read whose get_bars page hit the
// stored row cap or reported incomplete evidence; the caller must narrow the
// date window.
var ErrBarWindowIncomplete = errors.New("get_bars evidence is incomplete; narrow the date window")

type StoredBarReader interface {
	GetBars(context.Context, *GetBarsParams) (Result, error)
}

type RetrospectiveMinutes struct {
	Cutoff        time.Time `json:"cutoff"`
	ReadAt        time.Time `json:"read_at"`
	Data          []BarRow  `json:"data"`
	Restored      []BarRow  `json:"restored"`
	Unproven      int       `json:"unproven_count"`
	NextCursor    string    `json:"next_cursor,omitempty"`
	RestoredLabel string    `json:"restored_label"`
}

// ReadRetrospectiveMinutes projects stored bars as of a cutoff. A later
// revision supersedes the returned price; the original cannot be inferred.
func ReadRetrospectiveMinutes(ctx context.Context, reader StoredBarReader, params GetBarsParams, start, cutoff time.Time) (RetrospectiveMinutes, error) {
	if cutoff.IsZero() || params.Tf != "1m" {
		return RetrospectiveMinutes{}, &CallError{Code: ErrorCodeValidationError}
	}
	result, err := reader.GetBars(ctx, &params)
	if err != nil {
		return RetrospectiveMinutes{}, err
	}
	body, err := json.Marshal(result)
	if err != nil {
		return RetrospectiveMinutes{}, &CallError{Code: ErrorCodeSchemaMismatch}
	}
	var envelope struct {
		Data     []BarRow `json:"data"`
		Unknowns []struct {
			Field  string `json:"field"`
			Reason string `json:"reason"`
		} `json:"unknowns"`
	}
	if json.Unmarshal(body, &envelope) != nil || envelope.Data == nil {
		return RetrospectiveMinutes{}, &CallError{Code: ErrorCodeSchemaMismatch}
	}
	for _, unknown := range envelope.Unknowns {
		if unknown.Field == "data" && (unknown.Reason == "upstream_error" || unknown.Reason == "unavailable") {
			return RetrospectiveMinutes{}, &CallError{Code: ErrorCodeUpstreamUnavailable}
		}
		if (unknown.Field == "data" && unknown.Reason == "incomplete_evidence") ||
			(unknown.Field == "total" && unknown.Reason == "count_unavailable") {
			return RetrospectiveMinutes{}, fmt.Errorf("%w: %w", &CallError{Code: ErrorCodeValidationError}, ErrBarWindowIncomplete)
		}
	}
	cursor, _ := result["next_cursor"].(string)
	view := RetrospectiveMinutes{
		Cutoff: cutoff, ReadAt: time.Now(), Data: []BarRow{}, Restored: []BarRow{},
		NextCursor: cursor, RestoredLabel: "사후 복원",
	}
	for _, row := range envelope.Data {
		if row.Time.Before(start) || row.Time.IsZero() || row.Time.Add(time.Minute).After(cutoff) {
			continue
		}
		if row.RevisedAt != nil && row.RevisedAt.After(cutoff) ||
			row.FirstReceivedAt != nil && row.FirstReceivedAt.After(cutoff) {
			view.Restored = append(view.Restored, row)
		} else if row.FirstReceivedAt == nil || row.FirstReceivedAt.IsZero() {
			view.Unproven++
		} else {
			view.Data = append(view.Data, row)
		}
	}
	return view, nil
}
