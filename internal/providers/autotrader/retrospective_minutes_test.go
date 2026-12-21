package autotrader

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type storedBarsFunc func(context.Context, *GetBarsParams) (Result, error)

func (f storedBarsFunc) GetBars(ctx context.Context, q *GetBarsParams) (Result, error) {
	return f(ctx, q)
}

func TestReadRetrospectiveMinutesRejectsIncompleteOrCappedPages(t *testing.T) {
	cutoff := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	params := GetBarsParams{Tf: "1m"}

	for _, unknown := range []map[string]any{
		{"field": "data", "reason": "incomplete_evidence"},
		{"field": "total", "reason": "count_unavailable"},
	} {
		unknown := unknown
		reader := storedBarsFunc(func(context.Context, *GetBarsParams) (Result, error) {
			return Result{"data": []any{}, "unknowns": []any{unknown}, "next_cursor": nil}, nil
		})
		_, err := ReadRetrospectiveMinutes(context.Background(), reader, params, cutoff.Add(-time.Hour), cutoff)
		var callErr *CallError
		if !errors.As(err, &callErr) || callErr.Code != ErrorCodeValidationError ||
			!errors.Is(err, ErrBarWindowIncomplete) || !strings.Contains(err.Error(), "narrow the date window") {
			t.Fatalf("unknown %v: err = %v", unknown, err)
		}
	}
}

func TestReadRetrospectiveMinutesStillRejectsReadErrors(t *testing.T) {
	cutoff := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	for _, reason := range []string{"upstream_error", "unavailable"} {
		reader := storedBarsFunc(func(context.Context, *GetBarsParams) (Result, error) {
			return Result{"data": []any{}, "unknowns": []any{map[string]any{"field": "data", "reason": reason}}}, nil
		})
		_, err := ReadRetrospectiveMinutes(context.Background(), reader, GetBarsParams{Tf: "1m"}, cutoff.Add(-time.Hour), cutoff)
		var callErr *CallError
		if !errors.As(err, &callErr) || callErr.Code != ErrorCodeUpstreamUnavailable {
			t.Fatalf("%s: err = %v", reason, err)
		}
	}
}
