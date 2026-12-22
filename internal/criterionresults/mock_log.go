package criterionresults

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// MockReadLog shares a per-strategy log limit across criterion requests.
type MockReadLog struct {
	Logger *slog.Logger

	mu        sync.Mutex
	last      map[string]time.Time
	nextSweep time.Time
}

func (l *MockReadLog) record(ctx context.Context, strategyID string, err error) {
	if l == nil || l.Logger == nil {
		return
	}

	l.mu.Lock()
	now := time.Now()
	if !now.Before(l.nextSweep) {
		for id, last := range l.last {
			if now.Sub(last) >= time.Minute {
				delete(l.last, id)
			}
		}
		l.nextSweep = now.Add(time.Minute)
	}
	if last, seen := l.last[strategyID]; seen && now.Sub(last) < time.Minute {
		l.mu.Unlock()
		return
	}
	if l.last == nil {
		l.last = make(map[string]time.Time)
	}
	l.last[strategyID] = now
	l.mu.Unlock()

	l.Logger.WarnContext(ctx, "criterion mock read failed", "strategy_id", strategyID, "error_class", mockErrorClass(err))
}

func mockErrorClass(err error) string {
	var call *autotrader.CallError
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, errMockResponse):
		return "invalid_response"
	case errors.As(err, &call):
		// Only emit known codes, never the error text or a provider-supplied value.
		switch call.Code {
		case autotrader.ErrorCodeTimeout, autotrader.ErrorCodeValidationError, autotrader.ErrorCodeSchemaMismatch,
			autotrader.ErrorCodeUpstreamUnavailable, autotrader.ErrorCodeAuthMissing, autotrader.ErrorCodeAuthInvalid,
			autotrader.ErrorCodeScopeDenied, autotrader.ErrorCodeFeatureOff:
			return string(call.Code)
		}
	}
	return "source_read_failed"
}
