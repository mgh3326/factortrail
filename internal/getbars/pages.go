package getbars

import (
	"context"
	"encoding/json"
	"errors"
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

// ReadUpbit reads every page of one date window. A cut or failed page
// invalidates all rows in the window, including rows from earlier pages.
func ReadUpbit(ctx context.Context, reader autotrader.StoredBarReader, symbol, tf string, from, to time.Time) ([]autotrader.BarRow, error) {
	market := autotrader.GetBarsParamsMarket("crypto")
	maxPages := 8
	if tf == "1m" {
		maxPages = 9 // Three full days contain 4,320 minutes.
	}
	var rows []autotrader.BarRow
	var cursor *string
	for page := 0; page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		limit := maxLimit
		result, err := reader.GetBars(ctx, &autotrader.GetBarsParams{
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
		rows = append(rows, data...)
		if next == nil || *next == "" {
			return rows, nil
		}
		cursor = next
	}
	return nil, ErrPageLimit
}

func decodePage(result autotrader.Result) ([]autotrader.BarRow, *string, error) {
	body, err := json.Marshal(result)
	if err != nil {
		return nil, nil, errEnvelope
	}
	var envelope struct {
		Data       []autotrader.BarRow         `json:"data"`
		NextCursor *string                     `json:"next_cursor"`
		Unknowns   []autotrader.MinutesUnknown `json:"unknowns"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return nil, nil, errEnvelope
	}
	cut := false
	for _, unknown := range envelope.Unknowns {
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
	return envelope.Data, envelope.NextCursor, nil
}
