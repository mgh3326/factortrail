package criterionresults

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/topdown"
)

// MockSource reads AT's mock (paper and demo) round trips. retro_trades covers
// closed live journals only, so mock fills are not there.
type MockSource interface {
	MockRoundTrips(context.Context, *autotrader.MockRoundTripsParams) (autotrader.Result, error)
}

// DirectSource is a mock source that reads the mock journal itself: the DB
// reader. It also says what the retro/v1 envelope cannot, so none of it is
// guessed here. The AT HTTP upstream is not one.
type DirectSource interface {
	MockSource
	StrategyTrips(context.Context, *autotrader.MockRoundTripsParams) (StrategyPage, error)
}

// StrategyPage holds the complete mock round trips of one strategy from a single snapshot.
type StrategyPage struct {
	Result autotrader.Result
	// Resting holds the data indexes of open round trips whose entry has no
	// fill yet. They are not fills.
	Resting map[int]bool
	Missing Missing
}

// Missing says why the snapshot does not hold the strategy's round trips.
type Missing int

const (
	MissingNothing Missing = iota
	// MissingStrategy: this strategy's journal is past the read cap.
	MissingStrategy
	// MissingSource: a mock source could not be read, for any strategy.
	MissingSource
)

var errStrategyIncomplete = errors.New("mock round trips of this strategy are incomplete")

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
// Status is ok are there numbers. Fills counts round trips that are open or
// closed, less the resting ones a DirectSource names; States counts every round
// trip in the period by AT's state.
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

type mockRow struct {
	StrategyID string     `json:"strategy_id"`
	Mode       string     `json:"mode"`
	State      string     `json:"state"`
	Currency   string     `json:"currency"`
	PnL        *string    `json:"realized_pnl_amount"`
	OpenedAt   *time.Time `json:"opened_at"`
	FillTime   *time.Time `json:"fill_time"`
	ClosedAt   *time.Time `json:"closed_at"`

	resting bool
}

// mockReader remembers a failed read, so one outage is not waited out again for
// every version.
type mockReader struct {
	source   MockSource
	failures *MockReadLog
	failed   bool
}

func (m *mockReader) read(ctx context.Context, strategyID string, from *time.Time) Mock {
	unavailable := func(message string) Mock { return Mock{Status: MockUnavailable, Message: message} }
	if m.source == nil {
		return unavailable("the AT upstream is not configured")
	}
	if m.failed {
		return unavailable("AT mock round trips could not be read")
	}
	rows, truncated, err := mockRows(ctx, m.source, strategyID)
	if errors.Is(err, errStrategyIncomplete) {
		// One strategy's cap says nothing about the next version's.
		return unavailable("AT returned no complete list of mock round trips")
	}
	if err != nil {
		m.failures.record(ctx, strategyID, err)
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

// mockRows reads one direct snapshot or follows the HTTP source's cursors.
func mockRows(ctx context.Context, source MockSource, strategyID string) ([]mockRow, bool, error) {
	if direct, ok := source.(DirectSource); ok {
		got, err := direct.StrategyTrips(ctx, &autotrader.MockRoundTripsParams{StrategyId: &strategyID})
		switch {
		case err != nil:
			return nil, false, err
		case got.Missing == MissingStrategy:
			return nil, false, errStrategyIncomplete
		case got.Missing != MissingNothing:
			return nil, false, errMockSource
		}
		rows, _, _, err := decodeMockRows(got.Result, got.Resting, strategyID)
		return rows, false, err
	}

	var out []mockRow
	var cursor *string
	limit := mockPageSize
	for range mockMaxPages {
		got, err := source.MockRoundTrips(ctx, &autotrader.MockRoundTripsParams{StrategyId: &strategyID, Limit: &limit, Cursor: cursor})
		if err != nil {
			return nil, false, err
		}
		rows, next, truncated, err := decodeMockRows(got, nil, strategyID)
		if err != nil {
			return nil, false, err
		}
		out = append(out, rows...)
		if next == nil || *next == "" {
			return out, truncated, nil
		}
		cursor = next
	}
	return out, true, nil
}

var (
	errMockSource   = errors.New("a mock source could not be read")
	errMockResponse = errors.New("mock round trips response could not be decoded")
)

func decodeMockRows(result autotrader.Result, resting map[int]bool, strategyID string) ([]mockRow, *string, bool, error) {
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, nil, false, errMockResponse
	}
	var page struct {
		Data       *[]mockRow `json:"data"`
		NextCursor *string    `json:"next_cursor"`
		Truncated  bool       `json:"truncated"`
	}
	if err := json.Unmarshal(encoded, &page); err != nil || page.Data == nil {
		return nil, nil, false, errMockResponse
	}
	var rows []mockRow
	for i, row := range *page.Data {
		if row.StrategyID == strategyID && row.Mode == "mock" {
			row.resting = resting[i]
			rows = append(rows, row)
		}
	}
	return rows, page.NextCursor, page.Truncated, nil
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
		if row.State == "closed" || (row.State == "open" && !row.resting) {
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
