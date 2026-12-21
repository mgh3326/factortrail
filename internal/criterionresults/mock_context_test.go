package criterionresults

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// deadlineCheckingMock refuses reads whose context gained a short deadline.
// The criterion reader must preserve the caller's context for HTTP upstreams
// instead of imposing the DB mock budget on every source.
type deadlineCheckingMock struct{}

func (deadlineCheckingMock) MockRoundTrips(ctx context.Context, p *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
	if _, ok := ctx.Deadline(); ok {
		return nil, errors.New("mock source received a deadline the caller did not set")
	}
	return autotrader.Result{
		"data": []any{map[string]any{
			"strategy_id": *p.StrategyId, "mode": "mock", "state": "closed", "currency": "USD",
			"realized_pnl_amount": "1.00", "opened_at": "2026-05-04T00:00:00Z",
			"fill_time": nil, "closed_at": nil,
		}},
		"next_cursor": nil, "truncated": false, "total": json.Number("1"),
	}, nil
}

func TestMockReadPreservesCallerContextDeadline(t *testing.T) {
	store := &memStore{versions: []predictions.CriterionVersion{version(1, "swing low", 2)}}
	got := read(t, reader(store, deadlineCheckingMock{}), Query{}).Versions[0].Mock
	if got.Status != MockOK || got.Fills == nil || *got.Fills != 1 {
		t.Fatalf("mock status = %+v, want an uncapped HTTP read", got)
	}
}
