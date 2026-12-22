package getbars

import (
	"context"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// GetBars implements the retro/v1 get_bars operation.
func (r Reader) GetBars(ctx context.Context, params *autotrader.GetBarsParams) (autotrader.Result, error) {
	return r.getBars(ctx, params, false)
}

// readUpbitWindow returns a bounded consumer window from one store snapshot.
func (r Reader) readUpbitWindow(ctx context.Context, params *autotrader.GetBarsParams) (autotrader.Result, error) {
	return r.getBars(ctx, params, true)
}

func (r Reader) getBars(ctx context.Context, params *autotrader.GetBarsParams, upbitOnly bool) (autotrader.Result, error) {
	req, err := parseRequest(params)
	if err != nil {
		return nil, err
	}
	if upbitOnly {
		if req.market != "crypto" || req.cursor != nil || int(req.to.Sub(req.from)/(24*time.Hour))+1 > WindowDays(req.tf) {
			return nil, validationError()
		}
		req.upbitOnly = true
		req.limit = maxSourceRows // A bounded Upbit window fits on one internal page.
	}
	lo, hi := kstWindow(req.from, req.to)
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	asOf := now().UTC()
	u := newUnknowns()

	baseDigest := map[string]string{
		"symbol": req.normalized,
		"tf":     req.tf,
		"start":  dateText(req.from),
		"end":    dateText(req.to),
	}
	if req.explicitMarket {
		baseDigest["market"] = req.market
	}
	digest := paramsDigest(baseDigest)
	offset, err := decodeCursor(req.cursor, digest)
	if err != nil {
		return nil, err
	}

	if _, ok := aggregated[req.tf]; ok {
		return r.readAggregated(ctx, req, lo, hi, asOf, offset, digest, u)
	}
	var rows []orderedRow
	var total any
	var dataAsOf time.Time
	switch {
	case req.tf == "1d":
		rows, total, dataAsOf, err = r.readDailyDB(ctx, req, lo, hi, u)
		if err != nil {
			return nil, err
		}
	case req.tf == "1m":
		rows, total, dataAsOf, err = r.readMinuteDB(ctx, req, lo, hi, u)
		if err != nil {
			return nil, err
		}
	default:
		// 5m and 60m are in the contract enum but unsupported by both readers.
		u.note("data", "unsupported")
	}
	return buildResponse(asOf, dataAsOf, rows, total, req.limit, req.cursor, digest, offset, u), nil
}

func hasMinuteExtras(market, tf string) bool {
	return tf == "1m" && (market == "kr" || market == "us")
}

func (r Reader) readStore(ctx context.Context, q StoreQuery) (StoreData, error) {
	if r.Store == nil {
		return StoreData{}, &autotrader.CallError{Code: autotrader.ErrorCodeUpstreamUnavailable}
	}
	data, err := r.Store.ReadGetBars(ctx, q)
	if err != nil {
		return StoreData{}, callError(err)
	}
	return data, nil
}

func (r Reader) readDailyDB(ctx context.Context, req request, lo, hi time.Time, u *unknowns) ([]orderedRow, any, time.Time, error) {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	asOf := now().UTC()
	data, err := r.readStore(ctx, StoreQuery{
		Market: req.market, Symbol: req.normalized, TF: "1d", From: lo, Until: hi, Cap: maxSourceRows, UpbitOnly: req.upbitOnly,
		NeedCoverage: req.upbitOnly, AsOf: asOf,
	})
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	var rows []orderedRow
	var total any
	var dataAsOf time.Time
	if data.DailyErr != nil {
		u.note("data", readReason(data.DailyErr))
		return nil, nil, time.Time{}, nil
	}
	times := make([]time.Time, len(data.Daily))
	for i, bar := range data.Daily {
		rows = append(rows, dailyRow(bar, req))
		times[i] = bar.Time
	}
	dataAsOf = maxTime(times)
	truncated := len(data.Daily) >= maxSourceRows
	if truncated {
		u.note("data", "incomplete_evidence")
	} else {
		total = len(data.Daily)
	}
	if len(data.Daily) == 0 && req.market == "crypto" {
		u.note("data", "missing_data")
	}
	if req.upbitOnly && data.CoverageErr == nil && len(data.Coverage) > 0 {
		slotFrom, slotUntil := req.from, req.to.AddDate(0, 0, 1)
		present := make(map[time.Time]bool, len(data.Daily))
		for _, bar := range data.Daily {
			present[bar.Time.UTC()] = true
		}
		for open := slotFrom; open.Before(slotUntil); open = open.Add(24 * time.Hour) {
			if open.Add(24*time.Hour).After(asOf) || truncated && open.Add(24*time.Hour).After(dataAsOf.Add(24*time.Hour)) || present[open.UTC()] || !coverageCovers(data.Coverage, open, open.Add(24*time.Hour)) {
				continue
			}
			rows = append(rows, noTradeRow(req, open, 24*time.Hour))
			if open.After(dataAsOf) {
				dataAsOf = open
			}
		}
		sortRowsByTime(rows)
		total = len(rows)
	}
	return rows, total, dataAsOf, nil
}

func (r Reader) readMinuteDB(ctx context.Context, req request, lo, hi time.Time, u *unknowns) ([]orderedRow, any, time.Time, error) {
	data, err := r.readStore(ctx, StoreQuery{
		Market: req.market, Symbol: req.normalized, TF: "1m", From: lo, Until: hi, Cap: maxSourceRows, UpbitOnly: req.upbitOnly,
		NeedEarliest: hasMinuteExtras(req.market, "1m"),
	})
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	var rows []orderedRow
	var total any
	if data.MinutesErr != nil {
		u.note("data", readReason(data.MinutesErr))
		return nil, nil, time.Time{}, nil
	}
	times := make([]time.Time, len(data.Minutes))
	for i, bar := range data.Minutes {
		rows = append(rows, minuteRow(bar, req))
		times[i] = bar.Time
	}
	dataAsOf := maxTime(times)
	if len(data.Minutes) >= maxSourceRows {
		u.note("data", "incomplete_evidence")
	} else {
		total = len(data.Minutes)
	}
	if len(data.Minutes) == 0 && req.market == "crypto" {
		u.note("data", "missing_data")
	}
	if hasMinuteExtras(req.market, "1m") {
		if data.EarliestErr != nil {
			u.note("data", readReason(data.EarliestErr))
		} else if data.Earliest == nil || lo.Before(*data.Earliest) {
			u.note("data", "missing_data")
		}
	}
	return rows, total, dataAsOf, nil
}

func (r Reader) readAggregated(ctx context.Context, req request, lo, hi, asOf time.Time, offset int, digest string, u *unknowns) (autotrader.Result, error) {
	size := aggregated[req.tf]
	loadHi := hi.Add(size)
	data, err := r.readStore(ctx, StoreQuery{
		Market: req.market, Symbol: req.normalized, TF: "1m", From: lo, Until: loadHi, Cap: minuteRowCap, UpbitOnly: req.upbitOnly,
		NeedEarliest: hasMinuteExtras(req.market, "1m"),
		NeedCoverage: req.market == "crypto",
		AsOf:         asOf,
	})
	if err != nil {
		return nil, err
	}
	var rows []orderedRow
	var total any
	var dataAsOf time.Time
	if data.MinutesErr != nil {
		u.note("data", readReason(data.MinutesErr))
	} else {
		truncated := len(data.Minutes) >= minuteRowCap
		if truncated {
			u.note("data", "incomplete_evidence")
		}
		if len(data.Minutes) == 0 && req.market == "crypto" {
			u.note("data", "missing_data")
		}
		if hasMinuteExtras(req.market, "1m") {
			if data.EarliestErr != nil {
				u.note("data", readReason(data.EarliestErr))
			} else if data.Earliest == nil || lo.Before(*data.Earliest) {
				u.note("data", "missing_data")
			}
		}
		agg := aggregateMinutes(req.normalized, data.Minutes, req.market, req.tf)
		if agg.unaligned > 0 {
			u.note("data", "unsupported")
		}
		var loadedUntil time.Time
		if truncated && len(data.Minutes) > 0 {
			times := make([]time.Time, len(data.Minutes))
			for i := range data.Minutes {
				times[i] = data.Minutes[i].Time
			}
			loadedUntil = maxTime(times)
		}
		closed := selectClosed(agg.bars, lo, hi, asOf, loadedUntil)
		rangesOK := false
		if req.market == "crypto" {
			for _, bar := range closed {
				if needsCoverage(bar) {
					if data.CoverageErr != nil {
						u.note("coverage", readReason(data.CoverageErr))
					} else {
						rangesOK = true
					}
					break
				}
			}
		}
		applyCoverage(closed, req.market, data.Coverage, rangesOK)
		if req.upbitOnly && data.CoverageErr == nil && len(data.Coverage) > 0 {
			present := make(map[time.Time]aggBar, len(closed))
			for _, bar := range closed {
				present[bar.Start.UTC()] = bar
			}
			for open := lo.Truncate(size); open.Before(hi); open = open.Add(size) {
				if open.Before(lo) || open.Add(size).After(asOf) || open.Add(size).After(hi) || truncated && open.Add(size).After(loadedUntil) {
					continue
				}
				if bar, ok := present[open.UTC()]; ok {
					rows = append(rows, aggRow(bar, req))
					if bar.Start.After(dataAsOf) {
						dataAsOf = bar.Start
					}
				} else if coverageCovers(data.Coverage, open, open.Add(size)) {
					rows = append(rows, noTradeRow(req, open, size))
				}
			}
			if !truncated {
				total = len(rows)
			}
			sortRowsByTime(rows)
		} else {
			for _, bar := range closed {
				rows = append(rows, aggRow(bar, req))
				if bar.Start.After(dataAsOf) {
					dataAsOf = bar.Start
				}
			}
		}
		if !truncated {
			total = len(closed)
		}
	}
	return buildResponse(asOf, dataAsOf, rows, total, req.limit, req.cursor, digest, offset, u), nil
}
