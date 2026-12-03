package autotrader

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"
)

// MinuteRequestSession is one venue/session window confirmed open by AT's
// exchange calendar.
type MinuteRequestSession struct {
	Key        MinuteRequestKey
	Start, End time.Time
}

// CurrentMinuteRequestSessions uses the same exchange calendar as collection.
// It fails closed when AT cannot return a confirmed active session.
func (p *Provider) CurrentMinuteRequestSessions(ctx context.Context, market, symbol string, now time.Time) ([]MinuteRequestSession, error) {
	return p.currentMinuteSessions(ctx, market, symbol, now, validMinuteRequestKey)
}

func (p *Provider) CurrentLatestMinuteSessions(ctx context.Context, market, symbol string, now time.Time) ([]MinuteRequestSession, error) {
	return p.currentMinuteSessions(ctx, market, symbol, now, validLatestKey)
}

func (p *Provider) currentMinuteSessions(ctx context.Context, market, symbol string, now time.Time, validKey func(MinuteRequestKey) bool) ([]MinuteRequestSession, error) {
	if (market != "kr" && market != "us") || !ValidSymbol(symbol) {
		return nil, &CallError{Code: ErrorCodeValidationError}
	}
	zoneName := "Asia/Seoul"
	marketParam := SessionObservationParamsMarketKr
	if market == "us" {
		zoneName = "America/New_York"
		marketParam = SessionObservationParamsMarketUs
	}
	zone, err := time.LoadLocation(zoneName)
	if err != nil {
		return nil, errors.New("market session timezone unavailable")
	}
	local := now.In(zone)
	year, month, day := local.Date()
	date := openapi_types.Date{Time: time.Date(year, month, day, 0, 0, 0, 0, time.UTC)}
	marketValue := marketParam
	limit := 100
	symbols := symbol
	result, err := p.SessionObservation(ctx, &SessionObservationParams{
		Date: date, Market: &marketValue, Symbols: &symbols, Limit: &limit,
	})
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, &CallError{Code: ErrorCodeSchemaMismatch}
	}
	var response SessionObservationResponse
	if err := json.Unmarshal(encoded, &response); err != nil {
		return nil, &CallError{Code: ErrorCodeSchemaMismatch}
	}
	open := make([]MinuteRequestSession, 0, len(response.Data))
	for _, row := range response.Data {
		if row.Symbol != symbol || string(row.Market) != market || row.Venue == nil || row.State == nil ||
			row.SessionStart == nil || row.SessionEnd == nil ||
			now.Before(*row.SessionStart) || !now.Before(*row.SessionEnd) {
			continue
		}
		switch *row.State {
		case SessionObservationRowStateObserved, SessionObservationRowStateNoTrades,
			SessionObservationRowStateNotCollected, SessionObservationRowStateDelayed:
		default:
			continue
		}
		key := MinuteRequestKey{Market: market, Symbol: symbol, Venue: *row.Venue, Session: string(row.Session)}
		if !validKey(key) {
			continue
		}
		open = append(open, MinuteRequestSession{Key: key, Start: *row.SessionStart, End: *row.SessionEnd})
	}
	return open, nil
}
