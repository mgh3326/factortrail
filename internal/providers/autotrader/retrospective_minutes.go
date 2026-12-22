package autotrader

import (
	"context"
	"encoding/json"
	"time"
)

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
	// Nil for a complete read, which keeps its fields unchanged.
	*IncompleteRead
}

// IncompleteRead marks a view whose source read stopped at its row cap: the
// rows are not the whole range, on any page, and Total is null.
type IncompleteRead struct {
	Total    *int             `json:"total"`
	Unknowns []MinutesUnknown `json:"unknowns"`
}

// MinutesUnknown is one unknown of the source envelope.
type MinutesUnknown struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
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
		Data     []BarRow         `json:"data"`
		Unknowns []MinutesUnknown `json:"unknowns"`
	}
	if json.Unmarshal(body, &envelope) != nil || envelope.Data == nil {
		return RetrospectiveMinutes{}, &CallError{Code: ErrorCodeSchemaMismatch}
	}
	var incomplete *IncompleteRead
	for _, unknown := range envelope.Unknowns {
		if unknown.Field != "data" {
			continue
		}
		switch unknown.Reason {
		case "upstream_error", "unavailable":
			return RetrospectiveMinutes{}, &CallError{Code: ErrorCodeUpstreamUnavailable}
		case "incomplete_evidence":
			incomplete = &IncompleteRead{Unknowns: []MinutesUnknown{unknown, {Field: "total", Reason: "count_unavailable"}}}
		}
	}
	cursor, _ := result["next_cursor"].(string)
	view := RetrospectiveMinutes{
		Cutoff: cutoff, ReadAt: time.Now(), Data: []BarRow{}, Restored: []BarRow{},
		NextCursor: cursor, RestoredLabel: "사후 복원", IncompleteRead: incomplete,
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
