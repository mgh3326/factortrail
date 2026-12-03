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
}

// ReadRetrospectiveMinutes projects stored bars as of a cutoff. A later
// revision supersedes the returned price; the original cannot be inferred.
func ReadRetrospectiveMinutes(ctx context.Context, reader StoredBarReader, params GetBarsParams, cutoff time.Time) (RetrospectiveMinutes, error) {
	if cutoff.IsZero() || params.Tf != "1m" {
		return RetrospectiveMinutes{}, &CallError{Code: ErrorCodeValidationError}
	}
	result, err := reader.GetBars(ctx, &params)
	if err != nil {
		return RetrospectiveMinutes{}, err
	}
	body, err := json.Marshal(result["data"])
	if err != nil {
		return RetrospectiveMinutes{}, &CallError{Code: ErrorCodeSchemaMismatch}
	}
	var rows []BarRow
	if json.Unmarshal(body, &rows) != nil || rows == nil {
		return RetrospectiveMinutes{}, &CallError{Code: ErrorCodeSchemaMismatch}
	}
	cursor, _ := result["next_cursor"].(string)
	view := RetrospectiveMinutes{
		Cutoff: cutoff, ReadAt: time.Now(), Data: []BarRow{}, Restored: []BarRow{},
		NextCursor: cursor, RestoredLabel: "사후 복원",
	}
	for _, row := range rows {
		if row.Time.IsZero() || row.Time.Add(time.Minute).After(cutoff) {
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
