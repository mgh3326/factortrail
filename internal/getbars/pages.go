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
// unattributed holds the opens that have a row with no venue and no confirmed
// Upbit row on any page: the window cannot tell whether Upbit has a candle
// there, and the caller decides what that means.
func ReadUpbit(ctx context.Context, reader autotrader.StoredBarReader, symbol, tf string, from, to time.Time) (rows []UpbitRow, unattributed map[time.Time]bool, err error) {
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
	var cursor *string
	for page := 0; page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		limit := maxLimit
		result, err := read(ctx, &autotrader.GetBarsParams{
			Symbol: symbol, Market: &market, Tf: autotrader.GetBarsParamsTf(tf), Limit: &limit, Cursor: cursor,
			From: openapi_types.Date{Time: from}, To: openapi_types.Date{Time: to},
		})
		if err != nil {
			return nil, nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		data, next, err := decodePage(result)
		if err != nil {
			return nil, nil, err
		}
		for _, row := range data {
			if row.Venue == nil || *row.Venue == "" {
				if unattributed == nil {
					unattributed = make(map[time.Time]bool)
				}
				unattributed[row.Time.UTC()] = true
			} else if strings.EqualFold(*row.Venue, "upbit") {
				rows = append(rows, row)
			}
		}
		if next == nil || *next == "" {
			for _, row := range rows {
				delete(unattributed, row.Time.UTC())
			}
			return rows, unattributed, nil
		}
		cursor = next
	}
	return nil, nil, ErrPageLimit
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
