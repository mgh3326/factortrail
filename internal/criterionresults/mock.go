package criterionresults

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/topdown"
)

// MockSource reads AT's mock (paper and demo) round trips. retro_trades covers
// closed live journals only, so mock fills are not there.
type MockSource interface {
	MockRoundTrips(context.Context, *autotrader.MockRoundTripsParams) (autotrader.Result, error)
}

// Mock fill statuses.
const (
	MockOK          = "ok"
	MockNoRunner    = "no_runner"
	MockUnavailable = "unavailable"
)

// NoRunnerMessage is shown when AT holds no mock round trip for a version's
// strategy_id: nothing runs it, which is not the same as zero fills.
const NoRunnerMessage = "no runner yet"

const (
	mockPageSize = 500
	mockMaxPages = 10
)

// Mock sums the mock round trips whose strategy_id is the version's. Only when
// Status is ok are there numbers. Fills counts round trips that are closed or
// open after an entry fill; an open round trip still awaiting its entry fill
// is not a fill. States counts every round trip in the period by AT's state.
type Mock struct {
	Status     string         `json:"status"`
	Message    string         `json:"message,omitempty"`
	Fills      *int           `json:"fills"`
	States     map[string]int `json:"states,omitempty"`
	Currencies []MockCurrency `json:"currencies,omitempty"`
	// Undated round trips carry no time, so a period cannot place them.
	Undated int `json:"undated,omitempty"`
	// Truncated: AT holds more rows than were read; the numbers cover the read
	// ones only.
	Truncated bool `json:"truncated,omitempty"`
}

// MockCurrency is one currency's realized result over closed round trips. PnL
// is null when none records one; UnknownPnL counts the ones left out of it.
type MockCurrency struct {
	Currency   string  `json:"currency"`
	Closed     int     `json:"closed"`
	PnL        *string `json:"pnl"`
	UnknownPnL int     `json:"unknown_pnl"`
}

type mockLeg struct {
	Role   string `json:"role"`
	Status string `json:"status"`
}

type mockRow struct {
	StrategyID string     `json:"strategy_id"`
	Mode       string     `json:"mode"`
	State      string     `json:"state"`
	Reason     *string    `json:"reason"`
	Currency   string     `json:"currency"`
	PnL        *string    `json:"realized_pnl_amount"`
	OpenedAt   *time.Time `json:"opened_at"`
	FillTime   *time.Time `json:"fill_time"`
	ClosedAt   *time.Time `json:"closed_at"`
	Legs       []mockLeg  `json:"legs"`
}

// mockReader remembers a failed read, so one outage is not waited out again for
// every version. An incomplete envelope for one strategy is not an outage and
// must not suppress other strategies' complete reads.
type mockReader struct {
	source MockSource
	failed bool
}

var errMockIncomplete = errors.New("mock round trips source could not be read completely")

// mockReadBudget bounds the combined mock-read time across all versions in
// one criterion result page. A source outage converted to an incomplete
// envelope by the DB savepoint must not cost one statement timeout per version.
var mockReadBudget = 3 * time.Second

func (m *mockReader) read(ctx context.Context, strategyID string, from *time.Time) Mock {
	unavailable := func(message string) Mock { return Mock{Status: MockUnavailable, Message: message} }
	if m.source == nil {
		return unavailable("the AT upstream is not configured")
	}
	if m.failed {
		return unavailable("AT mock round trips could not be read")
	}
	if ctx.Err() != nil {
		m.failed = true
		return unavailable("AT mock round trips could not be read")
	}
	rows, truncated, err := mockRows(ctx, m.source, strategyID)
	if err != nil {
		if !errors.Is(err, errMockIncomplete) || ctx.Err() != nil {
			m.failed = true
		}
		return unavailable("AT mock round trips could not be read")
	}
	if ctx.Err() != nil {
		m.failed = true
		return unavailable("AT mock round trips could not be read")
	}
	if len(rows) == 0 {
		if truncated {
			return unavailable("AT returned no complete list of mock round trips")
		}
		return Mock{Status: MockNoRunner, Message: NoRunnerMessage}
	}
	return sumMock(rows, from, truncated)
}

// mockRows pages through the mock round trips of one strategy.
func mockRows(ctx context.Context, source MockSource, strategyID string) ([]mockRow, bool, error) {
	var out []mockRow
	var cursor *string
	limit := mockPageSize
	for range mockMaxPages {
		result, err := source.MockRoundTrips(ctx, &autotrader.MockRoundTripsParams{StrategyId: &strategyID, Limit: &limit, Cursor: cursor})
		if err != nil {
			return nil, false, err
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			return nil, false, err
		}
		var page struct {
			Data       *[]mockRow `json:"data"`
			NextCursor *string    `json:"next_cursor"`
			Truncated  bool       `json:"truncated"`
			Total      *int       `json:"total"`
			Unknowns   []struct {
				Field  string `json:"field"`
				Reason string `json:"reason"`
			} `json:"unknowns"`
		}
		if err := json.Unmarshal(encoded, &page); err != nil || page.Data == nil {
			return nil, false, errors.New("mock round trips response could not be decoded")
		}
		if page.Total == nil {
			return nil, false, errMockIncomplete
		}
		for _, unknown := range page.Unknowns {
			if unknown.Field == "total" || strings.HasPrefix(unknown.Field, "source.") {
				return nil, false, errMockIncomplete
			}
		}
		for _, row := range *page.Data {
			if row.StrategyID == strategyID && row.Mode == "mock" {
				out = append(out, row)
			}
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			return out, page.Truncated, nil
		}
		cursor = page.NextCursor
	}
	return out, true, nil
}

func mockRowHasFill(row mockRow) bool {
	switch row.State {
	case "closed":
		return true
	case "open":
		awaitingFill := row.Reason != nil && *row.Reason == "awaiting_fill"
		if !awaitingFill {
			return true
		}
		for _, leg := range row.Legs {
			if leg.Role != "entry" {
				continue
			}
			switch leg.Status {
			case "filled", "partially_filled", "closed":
				return true
			}
		}
		return row.FillTime != nil
	default:
		return false
	}
}

func sumMock(rows []mockRow, from *time.Time, truncated bool) Mock {
	fills := 0
	out := Mock{Status: MockOK, Fills: &fills, Truncated: truncated,
		States: map[string]int{"open": 0, "closed": 0, "not_filled": 0, "unresolved": 0}}
	type currency struct {
		closed, unknown int
		pnl             big.Rat
	}
	byCurrency := map[string]*currency{}
	for _, row := range rows {
		if from != nil {
			at := row.ClosedAt
			if at == nil {
				at = row.FillTime
			}
			if at == nil {
				at = row.OpenedAt
			}
			if at == nil {
				out.Undated++
				continue
			}
			if at.Before(*from) {
				continue
			}
		}
		out.States[row.State]++
		if mockRowHasFill(row) {
			fills++
		}
		if row.State != "closed" {
			continue
		}
		c := byCurrency[row.Currency]
		if c == nil {
			c = &currency{}
			byCurrency[row.Currency] = c
		}
		c.closed++
		var pnl *big.Rat
		if row.PnL != nil {
			pnl, _ = topdown.ExactPrice(*row.PnL)
		}
		if pnl == nil {
			c.unknown++
		} else {
			c.pnl.Add(&c.pnl, pnl)
		}
	}
	for name, c := range byCurrency {
		row := MockCurrency{Currency: name, Closed: c.closed, UnknownPnL: c.unknown}
		if c.unknown < c.closed {
			pnl := topdown.ExactDecimal(&c.pnl)
			row.PnL = &pnl
		}
		out.Currencies = append(out.Currencies, row)
	}
	slices.SortFunc(out.Currencies, func(a, b MockCurrency) int { return compare(a.Currency, b.Currency) })
	return out
}
