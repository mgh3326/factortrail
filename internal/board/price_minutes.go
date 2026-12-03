package board

import (
	"context"
	"encoding/json"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type priceMinutes struct {
	Retro               bool
	LatestURL, RetroURL string
	Results             []latestPriceResult
	Stored              *autotrader.RetrospectiveMinutes
	Status              autotrader.LatestStatus
}

type latestPriceResult struct {
	Key    autotrader.MinuteRequestKey
	Result *autotrader.LatestMinutesResult
	Status autotrader.LatestStatus
}

// WithPriceMinutes enables symbol detail price reads and stored cutoff evidence.
func WithPriceMinutes(latest *autotrader.MinuteRequests, calendar MinuteSessionSource, stored autotrader.StoredBarReader) Option {
	return func(s *server) {
		s.latestMinutes = latest
		s.latestCalendar = calendar
		s.storedMinutes = stored
	}
}

func (s server) symbolPrices(ctx context.Context, selected selection, run autotrader.ScoringRun, symbol string, retro bool) *priceMinutes {
	latestURL := selected.url("/symbol", symbol)
	view := &priceMinutes{Retro: retro, LatestURL: latestURL, RetroURL: latestURL + "&price_mode=retro"}
	if selected.Market != "kr" && selected.Market != "us" {
		view.Status = autotrader.LatestUnsupported
		return view
	}
	if retro {
		if s.storedMinutes == nil {
			view.Status = autotrader.LatestProviderError
			return view
		}
		market := autotrader.GetBarsParamsMarket(selected.Market)
		day := run.CutoffAt.In(kst)
		if selected.Market == "us" {
			day = run.CutoffAt.In(etLoc)
			if day.Hour() >= 20 {
				day = day.AddDate(0, 0, 1)
			}
		}
		date := openapi_types.Date{Time: day}
		limit := 500
		stored, err := autotrader.ReadRetrospectiveMinutes(ctx, s.storedMinutes, autotrader.GetBarsParams{
			Market: &market, Symbol: symbol, Tf: "1m", From: date, To: date, Limit: &limit,
		}, run.CutoffAt)
		if err != nil {
			view.Status = autotrader.LatestErrorStatus(err)
		} else {
			view.Stored = &stored
		}
		return view
	}
	if s.latestMinutes == nil {
		view.Status = autotrader.LatestUnsupported
		return view
	}
	var sessions []MinuteSession
	if s.latestCalendar != nil {
		var err error
		sessions, err = s.latestCalendar.CurrentMinuteRequestSessions(ctx, selected.Market, symbol, nowFunc())
		if err != nil {
			view.Status = autotrader.LatestErrorStatus(err)
			return view
		}
	}
	if len(sessions) == 0 && selected.Market == "kr" {
		sessions = []MinuteSession{{Venue: "KRX", Session: "KRX_REGULAR"}}
	}
	if len(sessions) == 0 {
		view.Status = autotrader.LatestSessionClosed
		if s.latestCalendar == nil {
			view.Status = autotrader.LatestUnsupported
		}
	}
	seen := make(map[autotrader.MinuteRequestKey]bool)
	for _, session := range sessions {
		key := autotrader.MinuteRequestKey{Market: selected.Market, Symbol: symbol, Venue: session.Venue, Session: session.Session}
		if seen[key] {
			continue
		}
		seen[key] = true
		result, err := s.latestMinutes.Latest(ctx, key)
		item := latestPriceResult{Key: key}
		if err != nil {
			item.Status = autotrader.LatestErrorStatus(err)
		} else {
			item.Result = &result
		}
		view.Results = append(view.Results, item)
	}
	return view
}

func priceTime(t time.Time) string {
	if t.IsZero() {
		return "미확인"
	}
	return t.In(kst).Format("2006-01-02 15:04:05 MST")
}

func rawPrice(price json.RawMessage) string {
	var decimal string
	if json.Unmarshal(price, &decimal) == nil && decimal != "" {
		return decimal
	}
	var number json.Number
	if json.Unmarshal(price, &number) == nil && number != "" {
		return number.String()
	}
	return "미확인"
}
