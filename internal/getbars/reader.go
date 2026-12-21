package getbars

import (
	"context"
	"sort"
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

	baseDigest := map[string]string{
		"symbol": req.normalized,
		"tf":     req.tf,
		"start":  dateText(req.from),
		"end":    dateText(req.to),
	}
	if req.explicitMarket {
		baseDigest["market"] = req.market
	}
	chartConfigured := r.Chart != nil
	var digest, digestDB, digestFillwire string
	offset := 0
	desiredSource := ""
	if chartConfigured {
		dbValues := cloneDigest(baseDigest)
		dbValues["source"] = "db"
		digestDB = paramsDigest(dbValues)
		fwValues := cloneDigest(baseDigest)
		fwValues["source"] = "fillwire"
		digestFillwire = paramsDigest(fwValues)
		if req.cursor != nil {
			var found string
			offset, found, err = parseCursor(*req.cursor)
			if err != nil {
				return nil, err
			}
			switch found {
			case digestDB:
				desiredSource, digest = "db", digestDB
			case digestFillwire:
				desiredSource, digest = "fillwire", digestFillwire
			default:
				return nil, validationError()
			}
		}
	} else {
		digest = paramsDigest(baseDigest)
		offset, err = decodeCursor(req.cursor, digest)
		if err != nil {
			return nil, err
		}
	}

	served := chartServed{}
	servedOK := false
	if desiredSource != "db" {
		served, servedOK = r.chartBars(ctx, req, lo, hi, u)
	}
	source := "db"
	if servedOK && desiredSource != "db" {
		source = "fillwire"
	}
	if desiredSource != "" && source != desiredSource {
		return nil, validationError()
	}
	if chartConfigured {
		if source == "fillwire" {
			digest = digestFillwire
		} else {
			digest = digestDB
		}
	}

	if _, ok := aggregated[req.tf]; ok {
		return r.readAggregated(ctx, req, lo, hi, asOf, offset, digest, u)
	}
	var rows []orderedRow
	var total any
	var dataAsOf time.Time
	switch {
	case servedOK && req.tf == "1d":
		rows, total, dataAsOf, err = r.readChartedDaily(ctx, req, lo, hi, served, u)
		if err != nil {
			return nil, err
		}
	case servedOK && req.tf == "1m":
		rows, total, dataAsOf, err = r.readChartedMinutes(ctx, req, lo, hi, served, u)
		if err != nil {
			return nil, err
		}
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

func cloneDigest(values map[string]string) map[string]string {
	out := make(map[string]string, len(values)+1)
	for k, v := range values {
		out[k] = v
	}
	return out
}

func (r Reader) readChartedDaily(ctx context.Context, req request, lo, hi time.Time, served chartServed, u *unknowns) ([]orderedRow, any, time.Time, error) {
	data, err := r.readStore(ctx, StoreQuery{
		Market: req.market, Symbol: req.normalized, TF: "1d", From: lo, Until: hi, Cap: maxSourceRows,
	})
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	complete := data.DailyErr == nil
	if !complete {
		u.note("data", readReason(data.DailyErr))
	}
	merged := map[chartKey]DailyBar{}
	for _, bar := range data.Daily {
		merged[dailyKey(bar)] = bar
	}
	for _, bar := range served.daily {
		merged[dailyKey(bar)] = bar
	}
	keys := make([]chartKey, 0, len(merged))
	for key := range merged {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].at != keys[j].at {
			return keys[i].at < keys[j].at
		}
		return keys[i].venue < keys[j].venue
	})
	bars := make([]DailyBar, 0, len(keys))
	for _, key := range keys {
		bars = append(bars, merged[key])
	}
	rows, total, dataAsOf := finalizeDailyBars(bars, complete, served.missing, req, u)
	return rows, total, dataAsOf, nil
}

func (r Reader) readChartedMinutes(ctx context.Context, req request, lo, hi time.Time, served chartServed, u *unknowns) ([]orderedRow, any, time.Time, error) {
	data, err := r.readStore(ctx, StoreQuery{
		Market: req.market, Symbol: req.normalized, TF: "1m", From: lo, Until: hi, Cap: maxSourceRows,
	})
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	complete := data.MinutesErr == nil
	if !complete {
		u.note("data", readReason(data.MinutesErr))
	}
	merged := map[chartKey]MinuteBar{}
	for _, bar := range data.Minutes {
		merged[chartKey{at: bar.Time.UTC().UnixNano(), venue: venueOf(bar.Venue)}] = bar
	}
	for _, bar := range served.minutes {
		key := chartKey{at: bar.Time.UTC().UnixNano(), venue: venueOf(bar.Venue)}
		if existing, ok := merged[key]; ok {
			if bar.SourceEventAt == nil && existing.SourceEventAt != nil {
				bar.SourceEventAt = existing.SourceEventAt
			}
			if bar.Source == nil && existing.Source != nil {
				bar.Source = existing.Source
			}
			if bar.Volume == nil && existing.Volume != nil {
				bar.Volume = existing.Volume
			}
		}
		merged[key] = bar
	}
	keys := make([]chartKey, 0, len(merged))
	for key := range merged {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].at != keys[j].at {
			return keys[i].at < keys[j].at
		}
		return keys[i].venue < keys[j].venue
	})
	bars := make([]MinuteBar, 0, len(keys))
	for _, key := range keys {
		bars = append(bars, merged[key])
	}
	rows, total, dataAsOf := finalizeMinuteBars(bars, complete, served.missing, req, u)
	return rows, total, dataAsOf, nil
}

func dailyKey(bar DailyBar) chartKey {
	return chartKey{at: bar.Time.UTC().UnixNano(), venue: venueOf(bar.Venue)}
}

func finalizeDailyBars(bars []DailyBar, complete bool, missing []chartKey, req request, u *unknowns) ([]orderedRow, any, time.Time) {
	unresolved := !complete
	if complete && len(missing) > 0 {
		seen := map[chartKey]bool{}
		for _, bar := range bars {
			seen[dailyKey(bar)] = true
		}
		for _, key := range missing {
			if !seen[key] {
				unresolved = true
				break
			}
		}
	}
	if len(bars) > maxSourceRows {
		bars = bars[:maxSourceRows]
	}
	var total any
	if unresolved || len(bars) >= maxSourceRows {
		u.note("data", "incomplete_evidence")
	} else {
		total = len(bars)
	}
	rows := make([]orderedRow, 0, len(bars))
	var dataAsOf time.Time
	for _, bar := range bars {
		rows = append(rows, dailyRow(bar, req))
		if bar.Time.After(dataAsOf) {
			dataAsOf = bar.Time
		}
	}
	return rows, total, dataAsOf
}

func finalizeMinuteBars(bars []MinuteBar, complete bool, missing []chartKey, req request, u *unknowns) ([]orderedRow, any, time.Time) {
	unresolved := !complete
	if complete && len(missing) > 0 {
		seen := map[chartKey]bool{}
		for _, bar := range bars {
			seen[chartKey{at: bar.Time.UTC().UnixNano(), venue: venueOf(bar.Venue)}] = true
		}
		for _, key := range missing {
			if !seen[key] {
				unresolved = true
				break
			}
		}
	}
	if len(bars) > maxSourceRows {
		bars = bars[:maxSourceRows]
	}
	var total any
	if unresolved || len(bars) >= maxSourceRows {
		u.note("data", "incomplete_evidence")
	} else {
		total = len(bars)
	}
	rows := make([]orderedRow, 0, len(bars))
	var dataAsOf time.Time
	for _, bar := range bars {
		rows = append(rows, minuteRow(bar, req))
		if bar.Time.After(dataAsOf) {
			dataAsOf = bar.Time
		}
	}
	return rows, total, dataAsOf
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
