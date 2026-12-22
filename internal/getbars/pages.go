package getbars

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

var (
	ErrIncomplete = errors.New("stored bar read was cut")
	ErrPageLimit  = errors.New("stored bar read exceeded the page limit")
	errEnvelope   = errors.New("invalid stored bar envelope")
	errData       = errors.New("stored bar data unavailable")
	errVenue      = errors.New("stored bar venue unavailable")
)

// WindowDays bounds inclusive date ranges below the source row caps, even
// when an aggregate needs extra source minutes to close its final bucket.
func WindowDays(tf string) int {
	switch tf {
	case "1m":
		return 3
	case "15m", "1h", "4h":
		return 30
	default:
		return 360
	}
}

// UpbitRow carries the coverage-read status separately from the OHLC row.
type UpbitRow struct {
	autotrader.BarRow
	CoverageReadFailed bool
}

// ReadUpbit reads every page of one date window. A cut or failed page
// invalidates all rows in the window, including rows from earlier pages.
// An unattributed row at a required open is unresolved unless a page also
// supplies a confirmed Upbit row at that open. A nil predicate requires none.
func ReadUpbit(ctx context.Context, reader autotrader.StoredBarReader, symbol, tf string, from, to time.Time, required func(time.Time) bool) ([]UpbitRow, error) {
	market := autotrader.GetBarsParamsMarket("crypto")
	maxPages := 8
	if tf == "1m" {
		maxPages = 9 // Three full days contain 4,320 minutes.
	}
	read := reader.GetBars
	if direct, ok := reader.(interface {
		readUpbitWindow(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error)
	}); ok {
		read, maxPages = direct.readUpbitWindow, 1
	}
	var rows []UpbitRow
	var cursor *string
	var unattributed map[time.Time]bool
	for page := 0; page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		limit := maxLimit
		result, err := read(ctx, &autotrader.GetBarsParams{
			Symbol: symbol, Market: &market, Tf: autotrader.GetBarsParamsTf(tf), Limit: &limit, Cursor: cursor,
			From: openapi_types.Date{Time: from}, To: openapi_types.Date{Time: to},
		})
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data, next, err := decodePage(result)
		if err != nil {
			return nil, err
		}
		for _, row := range data {
			if row.Venue == nil || *row.Venue == "" {
				open := row.Time.UTC()
				if required != nil && required(open) {
					if unattributed == nil {
						unattributed = make(map[time.Time]bool)
					}
					unattributed[open] = true
				}
			} else if strings.EqualFold(*row.Venue, "upbit") {
				rows = append(rows, row)
			}
		}
		if next == nil || *next == "" {
			if len(unattributed) > 0 {
				for _, row := range rows {
					delete(unattributed, row.Time.UTC())
				}
				if len(unattributed) > 0 {
					return nil, errVenue
				}
			}
			return rows, nil
		}
		cursor = next
	}
	return nil, ErrPageLimit
}

func decodePage(result autotrader.Result) ([]UpbitRow, *string, error) {
	body, err := json.Marshal(result)
	if err != nil {
		return nil, nil, errEnvelope
	}
	var envelope struct {
		Data       []autotrader.BarRow         `json:"data"`
		Truncated  bool                        `json:"truncated"`
		NextCursor *string                     `json:"next_cursor"`
		Unknowns   []autotrader.MinutesUnknown `json:"unknowns"`
	}
	if json.Unmarshal(body, &envelope) != nil || envelope.Data == nil ||
		envelope.Truncated && (envelope.NextCursor == nil || *envelope.NextCursor == "") {
		return nil, nil, errEnvelope
	}
	cut, coverageFailed := false, false
	for _, unknown := range envelope.Unknowns {
		if unknown.Field == "coverage" && (unknown.Reason == "upstream_error" || unknown.Reason == "unavailable") {
			coverageFailed = true
		}
		if unknown.Field != "data" {
			continue
		}
		switch unknown.Reason {
		case "missing_data":
		case "incomplete_evidence":
			cut = true
		default:
			return nil, nil, errData
		}
	}
	if cut {
		return nil, nil, ErrIncomplete
	}
	rows := make([]UpbitRow, 0, len(envelope.Data))
	for _, row := range envelope.Data {
		rows = append(rows, UpbitRow{
			BarRow:             row,
			CoverageReadFailed: coverageFailed && row.CoverageReason != nil && *row.CoverageReason == autotrader.CollectionUnproven,
		})
	}
	return rows, envelope.NextCursor, nil
}
