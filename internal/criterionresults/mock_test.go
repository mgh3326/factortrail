package criterionresults

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type mockSourceFunc func(context.Context, *autotrader.MockRoundTripsParams) (autotrader.Result, error)

func (f mockSourceFunc) MockRoundTrips(ctx context.Context, params *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
	return f(ctx, params)
}

type directMockSource struct {
	MockSource
	read func(*autotrader.MockRoundTripsParams) (StrategyPage, error)
}

func (s directMockSource) StrategyTrips(_ context.Context, params *autotrader.MockRoundTripsParams) (StrategyPage, error) {
	return s.read(params)
}

func TestMockRowsDirectSnapshotAndHTTPPaging(t *testing.T) {
	const strategy = "criterion.learn.v1"
	data := make([]mockRow, mockPageSize+1)
	for i := range data {
		data[i] = mockRow{StrategyID: strategy, Mode: "mock", State: "open"}
	}
	t.Run("direct", func(t *testing.T) {
		calls := 0
		source := directMockSource{read: func(params *autotrader.MockRoundTripsParams) (StrategyPage, error) {
			calls++
			if params.StrategyId == nil || *params.StrategyId != strategy || params.Limit != nil || params.Cursor != nil {
				t.Fatalf("direct request = %+v", params)
			}
			return StrategyPage{Result: autotrader.Result{"data": data}, Resting: map[int]bool{mockPageSize: true}}, nil
		}}
		rows, truncated, err := mockRows(t.Context(), source, strategy)
		if calls != 1 || err != nil || truncated || len(rows) != len(data) || !rows[mockPageSize].resting {
			t.Fatalf("calls=%d rows=%d truncated=%t error=%v", calls, len(rows), truncated, err)
		}
	})
	t.Run("http", func(t *testing.T) {
		calls := 0
		source := mockSourceFunc(func(_ context.Context, params *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
			calls++
			if params.StrategyId == nil || *params.StrategyId != strategy || params.Limit == nil || *params.Limit != mockPageSize {
				t.Fatalf("HTTP request = %+v", params)
			}
			switch {
			case calls == 1 && params.Cursor == nil:
				return autotrader.Result{"data": data[:mockPageSize], "next_cursor": "page-2"}, nil
			case calls == 2 && params.Cursor != nil && *params.Cursor == "page-2":
				return autotrader.Result{"data": data[mockPageSize:]}, nil
			default:
				t.Fatalf("unexpected HTTP call %d: %+v", calls, params)
				return nil, nil
			}
		})
		rows, truncated, err := mockRows(t.Context(), source, strategy)
		if calls != 2 || err != nil || truncated || len(rows) != len(data) {
			t.Fatalf("calls=%d rows=%d truncated=%t error=%v", calls, len(rows), truncated, err)
		}
	})
}

func TestMockReadFailureLogsOncePerStrategy(t *testing.T) {
	var logs bytes.Buffer
	failures := &MockReadLog{Logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	const sensitive = "postgres://reader:secret@db/test SELECT secret FROM journal"
	calls := 0
	source := mockSourceFunc(func(context.Context, *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
		calls++
		return nil, errors.New(sensitive)
	})
	for _, strategy := range []string{"criterion.learn.v1", "criterion.learn.v1", "criterion.learn.v2"} {
		reader := mockReader{source: source, failures: failures}
		if got := reader.read(t.Context(), strategy, nil); got.Status != MockUnavailable || got.Fills != nil {
			t.Fatalf("failed read = %+v", got)
		}
	}
	got := logs.String()
	if calls != 3 || strings.Count(got, "\n") != 2 ||
		strings.Count(got, `"strategy_id":"criterion.learn.v1"`) != 1 ||
		strings.Count(got, `"strategy_id":"criterion.learn.v2"`) != 1 ||
		strings.Count(got, `"error_class":"source_read_failed"`) != 2 ||
		strings.Contains(got, "postgres://") || strings.Contains(got, "SELECT") || strings.Contains(got, "secret") {
		t.Fatalf("calls=%d logs=%s", calls, got)
	}
}
