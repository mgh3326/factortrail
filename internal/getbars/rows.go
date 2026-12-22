package getbars

import (
	"sort"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func decimalValue(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}

func optionalString(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}

func reasonValue(reason string) any {
	if reason == "" {
		return nil
	}
	return reason
}

func isFirstReceiptBatch(batchID *string) bool {
	if batchID == nil {
		return false
	}
	lower := strings.ToLower(*batchID)
	return !strings.Contains(lower, "backfill") && !strings.HasPrefix(lower, "promote-")
}

func dailyRow(bar DailyBar, req request) orderedRow {
	hints := map[string]string{}
	adjusted := any(false)
	missing := ""
	if req.market == "kr" {
		adjusted = nil
		hints["adjusted"] = "unavailable"
		missing = "unavailable"
	}
	if bar.Source == nil {
		hints["source"] = "unavailable"
		missing = "unavailable"
	}
	row := orderedRow{hints: hints}
	row.add("symbol", req.normalized)
	row.add("market", req.market)
	row.add("time", iso(bar.Time))
	row.add("open_price", decimalValue(bar.Open))
	row.add("high_price", decimalValue(bar.High))
	row.add("low_price", decimalValue(bar.Low))
	row.add("close_price", decimalValue(bar.Close))
	row.add("quantity", decimalValue(bar.Volume))
	row.add("currency", req.currency)
	row.add("unit", req.unit)
	row.add("source", optionalString(bar.Source))
	row.add("venue", optionalString(bar.Venue))
	row.add("adjusted", adjusted)
	row.add("missing_reason", reasonValue(missing))
	row.add("basis", "inference")
	return row
}

func minuteRow(bar MinuteBar, req request) orderedRow {
	hints := map[string]string{}
	adjusted := any(false)
	missing := ""
	if req.market == "kr" {
		adjusted = nil
		hints["adjusted"] = "unavailable"
		missing = "unavailable"
	}
	if bar.Source == nil {
		hints["source"] = "unavailable"
		missing = "unavailable"
	}
	row := orderedRow{hints: hints}
	row.add("symbol", req.normalized)
	row.add("market", req.market)
	row.add("time", iso(bar.Time))
	row.add("open_price", decimalValue(bar.Open))
	row.add("high_price", decimalValue(bar.High))
	row.add("low_price", decimalValue(bar.Low))
	row.add("close_price", decimalValue(bar.Close))
	row.add("quantity", decimalValue(bar.Volume))
	row.add("currency", req.currency)
	row.add("unit", req.unit)
	row.add("source", optionalString(bar.Source))
	row.add("venue", optionalString(bar.Venue))
	row.add("adjusted", adjusted)
	row.add("missing_reason", reasonValue(missing))
	row.add("basis", "inference")
	if req.market == "crypto" {
		if bar.SourceEventAt != nil {
			row.add("first_received_at", iso(*bar.SourceEventAt))
		} else {
			row.add("first_received_reason", "unavailable")
		}
		return row
	}
	if bar.SessionSegment != nil {
		row.add("session_segment", *bar.SessionSegment)
	}
	if bar.Value != nil {
		row.add("value", *bar.Value)
	} else {
		row.add("value_reason", "unavailable")
	}
	if isFirstReceiptBatch(bar.BatchID) && bar.RetrievedAt != nil {
		row.add("first_received_at", iso(*bar.RetrievedAt))
	} else {
		row.add("first_received_reason", "unavailable")
	}
	if bar.RevisedAt != nil {
		row.add("revised_at", iso(*bar.RevisedAt))
	}
	if bar.KrxOfficialClose != nil {
		row.add("krx_official_close", *bar.KrxOfficialClose)
	}
	return row
}

func aggRow(bar aggBar, req request) orderedRow {
	hints := map[string]string{}
	adjusted := any(false)
	missing := ""
	if req.market == "kr" {
		adjusted = nil
		hints["adjusted"] = "unavailable"
		missing = "unavailable"
	}
	if bar.Source == nil {
		reason := "unavailable"
		if bar.SourceMixed {
			reason = "source_mixed"
		}
		hints["source"] = reason
		if missing == "" {
			missing = reason
		}
	}
	if bar.Volume == nil {
		hints["quantity"] = "unavailable"
		if missing == "" {
			missing = "unavailable"
		}
	}
	row := orderedRow{hints: hints}
	row.add("symbol", req.normalized)
	row.add("market", req.market)
	row.add("time", iso(bar.Start))
	row.add("open_price", bar.Open)
	row.add("high_price", bar.High)
	row.add("low_price", bar.Low)
	row.add("close_price", bar.Close)
	row.add("quantity", decimalValue(bar.Volume))
	row.add("currency", req.currency)
	row.add("unit", req.unit)
	row.add("source", optionalString(bar.Source))
	row.add("venue", optionalString(bar.Venue))
	row.add("adjusted", adjusted)
	row.add("missing_reason", reasonValue(missing))
	row.add("basis", "inference")
	row.add("minutes_expected", bar.MinutesExpected)
	row.add("minutes_present", bar.MinutesPresent)
	if bar.SessionSegment != nil {
		row.add("session_segment", *bar.SessionSegment)
	}
	if bar.Value != nil {
		row.add("value", *bar.Value)
	} else {
		row.add("value_reason", "unavailable")
	}
	if bar.CoverageReason != nil {
		row.add("coverage_reason", *bar.CoverageReason)
	}
	return row
}

// noTradeRow is emitted only to internal Upbit window readers, and only when
// a stored coverage range proves the whole slot was collected with no candle.
func noTradeRow(req request, open time.Time, step time.Duration) orderedRow {
	hints := map[string]string{
		"open_price": "not_applicable", "high_price": "not_applicable", "low_price": "not_applicable",
		"close_price": "not_applicable", "quantity": "not_applicable", "source": "unavailable",
		"missing_reason": "not_applicable",
	}
	row := orderedRow{hints: hints}
	row.add("symbol", req.normalized)
	row.add("market", "crypto")
	row.add("time", iso(open))
	row.add("open_price", nil)
	row.add("high_price", nil)
	row.add("low_price", nil)
	row.add("close_price", nil)
	row.add("quantity", nil)
	row.add("currency", req.currency)
	row.add("unit", req.unit)
	row.add("source", nil)
	row.add("venue", "upbit")
	row.add("adjusted", false)
	row.add("missing_reason", nil)
	row.add("basis", "inference")
	row.add("minutes_expected", int(step/time.Minute))
	row.add("minutes_present", 0)
	row.add("value_reason", "unavailable")
	row.add("coverage_reason", string(autotrader.NoTradeMinutes))
	return row
}

func sortRowsByTime(rows []orderedRow) {
	rowTime := func(row orderedRow) time.Time {
		for _, field := range row.fields {
			if field.name == "time" {
				if text, ok := field.value.(string); ok {
					at, _ := time.Parse(time.RFC3339Nano, text)
					return at
				}
			}
		}
		return time.Time{}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rowTime(rows[i]).Before(rowTime(rows[j])) })
}

func maxTime(times []time.Time) time.Time {
	if len(times) == 0 {
		return time.Time{}
	}
	out := times[0]
	for _, t := range times[1:] {
		if t.After(out) {
			out = t
		}
	}
	return out
}

func buildResponse(asOf time.Time, dataAsOf time.Time, rows []orderedRow, total any, limit int, cursor *string, digest string, offset int, u *unknowns) autotrader.Result {
	end := offset + limit
	if offset > len(rows) {
		offset = len(rows)
	}
	if end > len(rows) {
		end = len(rows)
	}
	if end < offset {
		end = offset
	}
	page := rows[offset:end]
	nextOffset := offset + len(page)
	hasMore := nextOffset < len(rows)

	pageUnknowns := newUnknowns()
	for _, item := range u.items {
		pageUnknowns.note(item.field, item.reason)
	}
	if total == nil {
		pageUnknowns.note("total", "count_unavailable")
	}
	nullUnknowns(page, pageUnknowns)

	data := make([]map[string]any, 0, len(page))
	for i := range page {
		data = append(data, page[i].object())
	}
	var nextCursor any
	if hasMore {
		nextCursor = encodeCursor(nextOffset, digest)
	}
	var cursorValue any
	if cursor != nil {
		cursorValue = *cursor
	}
	var dataAsOfValue any
	if !dataAsOf.IsZero() {
		dataAsOfValue = iso(dataAsOf)
	}
	return autotrader.Result{
		"as_of":       iso(asOf),
		"data_as_of":  dataAsOfValue,
		"timezone":    timezoneName,
		"total":       total,
		"truncated":   hasMore,
		"limit":       limit,
		"cursor":      cursorValue,
		"next_cursor": nextCursor,
		"unknowns":    pageUnknowns.itemsAny(),
		"data":        data,
	}
}
