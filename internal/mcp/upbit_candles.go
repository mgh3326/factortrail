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

// fill requests the span between the first and last missing slots. Count is
// measured in slots so a page covers its full span even if Upbit omits candles
// for slots without trades. Older candles returned in that case are ignored.
func (u *upbitCandles) fill(ctx context.Context, market, tf string, step time.Duration, start, end time.Time, stored map[time.Time]chartBarOut) (map[time.Time]chartBarOut, error) {
	for start.Before(end) {
		if _, exists := stored[start]; !exists {
			break
		}
		start = start.Add(step)
	}
	for start.Before(end) {
		open := end.Add(-step)
		if _, exists := stored[open]; !exists {
			break
		}
		end = open
	}
	fetched := make(map[time.Time]chartBarOut)
	for start.Before(end) {
		count := min(upbitPageLimit, int(end.Sub(start)/step))
		pageStart := end.Add(-time.Duration(count) * step)
		rows, err := u.page(ctx, market, tf, step, end, count)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			open, err := time.Parse("2006-01-02T15:04:05", row.OpenUTC)
			if err != nil || row.Open == "" || row.High == "" || row.Low == "" || row.Close == "" {
				return nil, errors.New("invalid Upbit candle")
			}
			closeAt := open.Add(step)
			if open.Before(pageStart) || closeAt.After(end) || !open.Equal(open.Truncate(step)) {
				continue
			}
			if _, exists := stored[open]; exists {
				continue
			}
			fetched[open] = chartBarOut{
				OpenAt: open, CloseAt: closeAt, Open: row.Open.String(), High: row.High.String(),
				Low: row.Low.String(), Close: row.Close.String(), Volume: row.Volume.String(), Source: "upbit_api",
			}
		}
		end = pageStart
	}
	return fetched, nil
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
	u.mu.Lock()
	defer u.mu.Unlock()
	if wait := time.Until(u.lastRequest.Add(time.Second / 10)); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	u.lastRequest = time.Now()
	return u.client.Do(req)
}
