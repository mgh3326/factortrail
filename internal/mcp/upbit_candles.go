package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

const upbitPageLimit = 200

var publicUpbitCandles = newUpbitCandles(nil)

type upbitCandles struct {
	client      *http.Client
	mu          sync.Mutex
	lastRequest time.Time
}

func newUpbitCandles(transport http.RoundTripper) *upbitCandles {
	return &upbitCandles{client: &http.Client{
		Transport:     transport,
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type upbitCandle struct {
	OpenUTC string      `json:"candle_date_time_utc"`
	Open    json.Number `json:"opening_price"`
	High    json.Number `json:"high_price"`
	Low     json.Number `json:"low_price"`
	Close   json.Number `json:"trade_price"`
	Volume  json.Number `json:"candle_acc_trade_volume"`
}

// fill merges successive pages of actual candles into bars. Each completed
// page establishes coverage down to its oldest candle, or exhausts the
// requested window when the exchange returns fewer candles than requested.
func (u *upbitCandles) fill(ctx context.Context, market, tf string, step time.Duration, start, end time.Time, count int, bars map[time.Time]chartBarOut) (time.Time, error) {
	cursor := end
	for cursor.After(start) {
		open := cursor.Add(-step)
		if _, exists := bars[open]; !exists {
			break
		}
		cursor = open
	}
	if cursor.Equal(start) {
		return start, nil
	}

	var coveredFrom time.Time
	for remaining := count; remaining > 0; {
		limit := min(upbitPageLimit, remaining)
		rows, err := u.page(ctx, market, tf, step, cursor, limit)
		if err != nil {
			return coveredFrom, err
		}
		page := make(map[time.Time]chartBarOut, len(rows))
		oldest := cursor
		for _, row := range rows {
			open, err := time.Parse("2006-01-02T15:04:05", row.OpenUTC)
			if err != nil || row.Open == "" || row.High == "" || row.Low == "" || row.Close == "" {
				return coveredFrom, errors.New("invalid Upbit candle")
			}
			closeAt := open.Add(step)
			if closeAt.After(cursor) || !open.Equal(open.Truncate(step)) {
				continue
			}
			if open.Before(oldest) {
				oldest = open
			}
			page[open] = chartBarOut{
				OpenAt: open, CloseAt: closeAt, Open: row.Open.String(), High: row.High.String(),
				Low: row.Low.String(), Close: row.Close.String(), Volume: row.Volume.String(), Source: "upbit_api",
			}
		}
		for open, bar := range page {
			if _, exists := bars[open]; !exists {
				bars[open] = bar
			}
		}
		if len(rows) < limit {
			return start, nil
		}
		if oldest.Equal(cursor) {
			return coveredFrom, errors.New("Upbit candle page did not advance")
		}
		cursor = oldest
		// A present bar proves its slot without another page. Walk back over
		// consecutive present bars so stored history below the page's oldest
		// candle does not trigger reads of slots already answered.
		walked := false
		for cursor.After(start) {
			open := cursor.Add(-step)
			if _, exists := bars[open]; !exists {
				break
			}
			cursor = open
			walked = true
		}
		coveredFrom = cursor
		if walked && cursor.Equal(start) {
			return start, nil
		}
		remaining = count
		for open := range bars {
			if !open.Before(cursor) {
				remaining--
			}
		}
	}
	return coveredFrom, nil
}

func (u *upbitCandles) page(ctx context.Context, market, tf string, step time.Duration, end time.Time, count int) ([]upbitCandle, error) {
	path := "/v1/candles/minutes/" + strconv.Itoa(int(step/time.Minute))
	if tf == "1d" {
		path = "/v1/candles/days"
	}
	endpoint := url.URL{Scheme: "https", Host: "api.upbit.com", Path: path}
	query := url.Values{"market": {market}, "to": {end.Format(time.RFC3339)}, "count": {strconv.Itoa(count)}}
	endpoint.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := u.get(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("Upbit candle request failed")
	}
	const maxBody = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		return nil, errors.New("could not read Upbit candle response")
	}
	var rows []upbitCandle
	if err := json.Unmarshal(body, &rows); err != nil || rows == nil {
		return nil, errors.New("invalid Upbit candle response")
	}
	return rows, nil
}

// Share the request budget across timeframes, symbols and MCP handlers.
func (u *upbitCandles) get(req *http.Request) (*http.Response, error) {
	for {
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		u.mu.Lock()
		wait := time.Until(u.lastRequest.Add(time.Second / 10))
		if wait <= 0 {
			u.lastRequest = time.Now()
			u.mu.Unlock()
			return u.client.Do(req)
		}
		u.mu.Unlock()

		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-req.Context().Done():
			timer.Stop()
			return nil, req.Context().Err()
		}
	}
}
