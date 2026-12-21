package getbars

import (
	"context"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// GetBars implements the retro/v1 get_bars operation.
func (r Reader) GetBars(ctx context.Context, params *autotrader.GetBarsParams) (autotrader.Result, error) {
	req, err := parseRequest(params)
	if err != nil {
		return nil, err
	}
	lo, hi := kstWindow(req.from, req.to)
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	asOf := now().UTC()
	u := newUnknowns()

	served, servedOK := r.chartBars(ctx, req, lo, hi, u)

	digestValues := map[string]string{
		"symbol": req.normalized,
		"tf":     req.tf,
		"start":  dateText(req.from),
		"end":    dateText(req.to),
	}
	if req.explicitMarket {
		digestValues["market"] = req.market
	}
	digest := paramsDigest(digestValues)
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
	case servedOK && req.tf == "1d":
		rows = chartDailyRows(served.daily, req)
		total = servedTotal(len(rows), u)
		for _, bar := range served.daily {
			if bar.Time.After(dataAsOf) {
				dataAsOf = bar.Time
			}
		}
	case servedOK && req.tf == "1m":
		rows = chartMinuteRows(served.minutes, req)
		total = servedTotal(len(rows), u)
		for _, bar := range served.minutes {
			if bar.Time.After(dataAsOf) {
				dataAsOf = bar.Time
			}
		}
	case req.tf == "1d":
		var err error
		rows, total, dataAsOf, err = r.readDailyDB(ctx, req, lo, hi, u)
		if err != nil {
			return nil, err
		}
	case req.tf == "1m":
		var err error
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

func servedTotal(n int, u *unknowns) any {
	if n >= maxSourceRows {
		u.note("data", "incomplete_evidence")
		return nil
	}
	return n
}

func chartDailyRows(bars []DailyBar, req request) []orderedRow {
	out := make([]orderedRow, 0, len(bars))
	for _, bar := range bars {
		out = append(out, dailyRow(bar, req))
	}
	return out
}

func chartMinuteRows(bars []MinuteBar, req request) []orderedRow {
	out := make([]orderedRow, 0, len(bars))
	for _, bar := range bars {
		out = append(out, minuteRow(bar, req))
	}
	return out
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
	data, err := r.readStore(ctx, StoreQuery{
		Market: req.market, Symbol: req.normalized, TF: "1d", From: lo, Until: hi, Cap: maxSourceRows,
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
	if len(data.Daily) >= maxSourceRows {
		u.note("data", "incomplete_evidence")
	} else {
		total = len(data.Daily)
	}
	if len(data.Daily) == 0 && req.market == "crypto" {
		u.note("data", "missing_data")
	}
	return rows, total, dataAsOf, nil
}

func (r Reader) readMinuteDB(ctx context.Context, req request, lo, hi time.Time, u *unknowns) ([]orderedRow, any, time.Time, error) {
	data, err := r.readStore(ctx, StoreQuery{
		Market: req.market, Symbol: req.normalized, TF: "1m", From: lo, Until: hi, Cap: maxSourceRows,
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
		Market: req.market, Symbol: req.normalized, TF: "1m", From: lo, Until: loadHi, Cap: minuteRowCap,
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
		for _, bar := range closed {
			rows = append(rows, aggRow(bar, req))
			if bar.Start.After(dataAsOf) {
				dataAsOf = bar.Start
			}
		}
		if !truncated {
			total = len(closed)
		}
	}
	return buildResponse(asOf, dataAsOf, rows, total, req.limit, req.cursor, digest, offset, u), nil
}
