package board

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type priceMinutes struct {
	Market                                string
	Retro                                 bool
	HasRun                                bool
	LatestURL, RetroURL, ReadURL, NextURL string
	Pending                               bool
	CanRefresh                            bool
	Results                               []latestPriceResult
	LatestRSI                             []latestRSIValue
	LatestRSIError                        string
	Stored                                *autotrader.RetrospectiveMinutes
	Status                                autotrader.LatestStatus
}

type storedPriceView struct {
	Market string
	Row    autotrader.BarRow
}

func storedBar(market string, row autotrader.BarRow) storedPriceView {
	return storedPriceView{Market: market, Row: row}
}

// Basis is the stored minute bar's trading day and session.
func (v storedPriceView) Basis() string {
	session := ""
	if v.Row.SessionSegment != nil {
		session = string(*v.Row.SessionSegment)
	}
	return "거래일 " + tradingDay(v.Market, v.Row.Time) + " · " + priceSessionName(session)
}

type latestPriceResult struct {
	Key        autotrader.MinuteRequestKey
	Start, End time.Time
	Result     *autotrader.LatestMinutesResult
	Status     autotrader.LatestStatus
}

// WithPriceMinutes enables symbol detail price reads and stored cutoff evidence.
func WithPriceMinutes(latest *autotrader.MinuteRequests, calendar MinuteSessionSource, stored autotrader.StoredBarReader) Option {
	return func(s *server) {
		s.latestMinutes = latest
		if latest != nil {
			s.contextReader = latest
			s.contextCache = newLatestContextCache(latest)
		}
		s.latestCalendar = calendar
		s.storedMinutes = stored
	}
}

func (s server) symbolPrices(ctx context.Context, selected selection, run autotrader.ScoringRun, symbol string, query url.Values) *priceMinutes {
	latestURL := selected.url("/symbol", symbol)
	view := &priceMinutes{
		Market: selected.Market, Retro: query.Get("price_mode") == "retro", HasRun: true, LatestURL: latestURL,
		RetroURL: latestURL + "&price_mode=retro", ReadURL: selected.url("/symbol/prices", symbol),
	}
	if !view.Retro {
		view.CanRefresh = s.latestMinutes != nil && (selected.Market == "kr" || selected.Market == "us")
		view.Pending = view.CanRefresh
		if !view.Pending {
			view.Status = autotrader.LatestUnsupported
		}
		return view
	}
	if selected.Market != "kr" && selected.Market != "us" {
		view.Status = autotrader.LatestUnsupported
		return view
	}
	if s.storedMinutes == nil {
		view.Status = autotrader.LatestProviderError
		return view
	}
	market := autotrader.GetBarsParamsMarket(selected.Market)
	cutoff := run.CutoffAt
	day := cutoff.In(kst)
	start := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, kst)
	if selected.Market == "us" {
		local := cutoff.In(etLoc)
		start = time.Date(local.Year(), local.Month(), local.Day(), 20, 0, 0, 0, etLoc)
		if local.Before(start) {
			start = start.AddDate(0, 0, -1)
		}
	}
	limit := 500
	params := autotrader.GetBarsParams{
		Market: &market, Symbol: symbol, Tf: "1m", Limit: &limit,
		From: openapi_types.Date{Time: start.In(kst)}, To: openapi_types.Date{Time: day},
	}
	if cursor := query.Get("price_cursor"); cursor != "" {
		params.Cursor = &cursor
	}
	stored, err := autotrader.ReadRetrospectiveMinutes(ctx, s.storedMinutes, params, start, cutoff)
	if err != nil {
		view.Status = autotrader.LatestErrorStatus(err)
	} else {
		s.markCollectionRead("board", "research."+selected.Market+"_candles_1m")
		view.Stored = &stored
		if stored.NextCursor != "" {
			view.NextURL = view.RetroURL + "&price_cursor=" + url.QueryEscape(stored.NextCursor)
		}
	}
	return view
}

func (s server) latestSymbolPrices(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	selected, ok := parseSelection(query)
	symbol := query.Get("symbol")
	if s.latestMinutes == nil || !sameOrigin(r) || err != nil || !ok ||
		query.Get("market") == "" || !autotrader.ValidSymbol(symbol) {
		http.NotFound(w, r)
		return
	}
	if selected.RunID == "" {
		view := &priceMinutes{Market: selected.Market, LatestURL: selected.url("/symbol", symbol), ReadURL: selected.url("/symbol/prices", symbol), CanRefresh: true}
		if selected.Market != "kr" && selected.Market != "us" {
			view.Status = autotrader.LatestUnsupported
		} else {
			s.readLatestPrices(r.Context(), view, selected.Market, symbol)
		}
		s.render(w, r, "price-minutes", view, http.StatusOK)
		return
	}
	run, err := s.source.Symbol(r.Context(), selected.Market, selected.RunID, symbol)
	if err != nil || !applies(run, selected.Board) {
		http.NotFound(w, r)
		return
	}
	for _, row := range run.Boards[selected.Board] {
		if row.Symbol == symbol {
			view := s.symbolPrices(r.Context(), selected, run, symbol, url.Values{})
			view.Pending = false
			if view.Status == "" {
				s.readLatestPrices(r.Context(), view, selected.Market, symbol)
			}
			s.render(w, r, "price-minutes", view, http.StatusOK)
			return
		}
	}
	http.NotFound(w, r)
}

func (s server) readLatestPrices(ctx context.Context, view *priceMinutes, market, symbol string) {

	var sessions []MinuteSession
	if s.latestCalendar != nil {
		var err error
		sessions, err = s.latestCalendar.CurrentMinuteRequestSessions(ctx, market, symbol, nowFunc())
		if err != nil {
			view.Status = autotrader.LatestErrorStatus(err)
			return
		}
	}
	if len(sessions) == 0 && market == "kr" {
		local := nowFunc().In(kst)
		start := time.Date(local.Year(), local.Month(), local.Day(), 9, 0, 0, 0, kst)
		end := time.Date(local.Year(), local.Month(), local.Day(), 15, 30, 0, 0, kst)
		sessions = []MinuteSession{{Venue: "KRX", Session: "KRX_REGULAR", Start: start, End: end}}
	}
	if len(sessions) == 0 {
		view.Status = autotrader.LatestSessionClosed
		if s.latestCalendar == nil {
			view.Status = autotrader.LatestUnsupported
		}
	}
	seen := make(map[autotrader.MinuteRequestKey]bool)
	for _, session := range sessions {
		key := autotrader.MinuteRequestKey{Market: market, Symbol: symbol, Venue: session.Venue, Session: session.Session}
		if seen[key] {
			continue
		}
		seen[key] = true
		result, err := s.latestMinutes.Latest(ctx, key)
		item := latestPriceResult{Key: key, Start: session.Start, End: session.End}
		if err != nil {
			item.Status = autotrader.LatestErrorStatus(err)
		} else {
			s.markCollectionRead("board", "research."+market+"_candles_1m")
			item.Result = &result
		}
		view.Results = append(view.Results, item)
	}
	s.readLatestRSI(ctx, view, market, symbol, nowFunc())
}

func (s server) readLatestRSI(ctx context.Context, view *priceMinutes, market, symbol string, now time.Time) {
	var stored []MinuteBar
	if s.rsi != nil {
		bars, err := s.rsi.ReadSessionMinutes(ctx, market, symbol, now)
		if err != nil {
			view.LatestRSIError = "저장 분봉을 읽을 수 없습니다"
		} else {
			stored = bars
			s.markCollectionRead("board", "research."+market+"_candles_1m")
		}
	}
	view.LatestRSI = calculateLatestRSI(market, view.Results, stored, now)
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
