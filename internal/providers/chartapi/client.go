// Package chartapi reads bars from fillwire's chart read-through API
// (GET /v1/bars). fillwire reads the database first, fills the missing bars
// from the exchange and owns every write; this package only asks and folds
// the answers into the bars Factortrail's readers need.
//
// The API answers every expected bar of the range with a status. A 1m bar is
// confirmed (values), no_trade (final, no trade in that minute), forming or
// not_collected; a 1h or 4h bar can also be incomplete. Larger timeframes are
// folded from 1m bars here (UTC buckets), or read directly for 1d and for the
// series Direct names.
package chartapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Interval is a bar width as the API names it.
type Interval string

const (
	Interval1m Interval = "1m"
	Interval1h Interval = "1h"
	Interval4h Interval = "4h"
	Interval1d Interval = "1d"
)

// Direct reports whether i is read only as a direct bar (see Direct): the API
// stores no such bar, so a read of it cannot be of stored bars only.
func (i Interval) Direct() bool { return i == Interval1h || i == Interval4h }

// FinalAfterOpen is how long after its open a bar may still be forming: the
// API cannot hold it to be final before then. The values are fillwire's
// FinalAfterOpen for the crypto series Route serves (internal/chartapi/
// upbitsrc and binancesrc): 62s for a 1m bar, and the next UTC midnight for a
// 1d bar.
func FinalAfterOpen(i Interval) time.Duration {
	if i == Interval1d {
		return 24 * time.Hour
	}
	return 62 * time.Second
}

// Status is the closed set of per-bar answers the API gives.
type Status string

const (
	StatusConfirmed    Status = "confirmed"
	StatusForming      Status = "forming"
	StatusNoTrade      Status = "no_trade"
	StatusNotCollected Status = "not_collected"
	// StatusIncomplete: a 1h or 4h bar without every minute. An open bar
	// comes with the values so far, which are not its prices.
	StatusIncomplete Status = "incomplete"
)

// FillState is what the chart API's gap fill came to for one response. The
// closed set is none, skipped, ok, partial, timeout, rate_limited, busy, error and
// unavailable; an absent fill or an unknown word keeps whatever was sent.
type FillState string

const (
	FillNone        FillState = "none"
	FillSkipped     FillState = "skipped"
	FillOK          FillState = "ok"
	FillPartial     FillState = "partial"
	FillTimeout     FillState = "timeout"
	FillRateLimited FillState = "rate_limited"
	FillBusy        FillState = "busy"
	FillErrorState  FillState = "error"
	FillUnavailable FillState = "unavailable"
)

// MinTokenLength is the shortest bearer token accepted, the same rule as
// fillwire's chart-api serve.
const MinTokenLength = 16

// BarsPath is the chart endpoint of the API.
const BarsPath = "/v1/bars"

// Errors of one read. The reason never carries the response body, so nothing
// from the API can leak into a tool error.
var (
	// ErrUnsupported: the API does not serve the series (404).
	ErrUnsupported = errors.New("chart API does not serve the series")
	// ErrInvalid: the API refused the request (400).
	ErrInvalid = errors.New("chart API refused the request")
	// ErrUnavailable: transport error, timeout, unauthorized or a server error.
	ErrUnavailable = errors.New("chart API unavailable")
)

// Query names one series and a range. From is inclusive, To exclusive.
// Session is empty for the venue's regular series and "pre" or "post" for a
// US premarket or aftermarket series.
type Query struct {
	Market   string
	Venue    string
	Session  string
	Symbol   string
	Interval Interval
	From     time.Time
	To       time.Time
	NoFill   bool // request stored bars only; the zero value keeps the API default
}

// Bar holds the values of one confirmed bar as exact decimal text.
type Bar struct {
	Open   string
	High   string
	Low    string
	Close  string
	Volume string // "" when the API had no volume
}

// BarStatus is one expected bar of a response. Bar is set only for a
// confirmed bar (and for a forming or incomplete bar the upstream had values
// for).
type BarStatus struct {
	Time   time.Time
	Status Status
	Bar    *Bar
}

// Response answers one Query.
type Response struct {
	Bars       []BarStatus
	Fill       FillState
	WriteMode  string
	Inserted   int
	Continuing bool
	WriteError bool
}

// Source is what the bar builders need. *Client satisfies it; tests use a fake.
// Bars must return when ctx ends: Walk's time limit and the caller's
// cancellation reach a read only through ctx, and Walk makes the read in the
// caller's goroutine, so a Bars that ignores ctx holds the walk.
type Source interface {
	Bars(ctx context.Context, q Query) (Response, error)
}

// Client calls the chart API with one bearer token.
type Client struct {
	base   string
	token  string
	client *http.Client
}

// New validates the API URL and token and returns a client. The URL must be
// http or https with a loopback host (localhost or a loopback IP literal),
// and the token must hold at least MinTokenLength characters.
func New(baseURL, token string) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("chart API URL must be an http or https URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("chart API URL holds only scheme, host and port")
	}
	host := u.Hostname()
	if host != "localhost" {
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return nil, errors.New("chart API URL must be loopback (localhost, 127.0.0.1 or [::1])")
		}
	}
	if len(token) < MinTokenLength {
		return nil, fmt.Errorf("chart API token must be at least %d characters", MinTokenLength)
	}
	return &Client{
		base:  strings.TrimRight(baseURL, "/"),
		token: token,
		client: &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// Bars asks the API for the statuses of the expected bars in q.
func (c *Client) Bars(ctx context.Context, q Query) (Response, error) {
	v := url.Values{}
	v.Set("market", q.Market)
	v.Set("venue", q.Venue)
	if q.Session != "" {
		v.Set("session", q.Session)
	}
	v.Set("symbol", q.Symbol)
	v.Set("interval", string(q.Interval))
	if q.NoFill {
		v.Set("fill", "none")
	}
	v.Set("from", q.From.UTC().Format(time.RFC3339))
	v.Set("to", q.To.UTC().Format(time.RFC3339))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+BarsPath+"?"+v.Encode(), nil)
	if err != nil {
		return Response{}, ErrUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return Response{}, ErrUnavailable
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return Response{}, ErrUnsupported
	case resp.StatusCode == http.StatusBadRequest:
		return Response{}, ErrInvalid
	case resp.StatusCode != http.StatusOK:
		return Response{}, ErrUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		return Response{}, ErrUnavailable
	}
	return decode(body)
}

const maxBody = 8 << 20

type wireBar struct {
	Time   string  `json:"time"`
	Status Status  `json:"status"`
	Open   *string `json:"open"`
	High   *string `json:"high"`
	Low    *string `json:"low"`
	Close  *string `json:"close"`
	Volume *string `json:"volume"`
}

type wireResponse struct {
	Bars      []wireBar `json:"bars"`
	WriteMode string    `json:"write_mode"`
	Fill      *struct {
		State      FillState `json:"state"`
		Inserted   int       `json:"inserted"`
		Continuing bool      `json:"continuing"`
		WriteError string    `json:"write_error"`
	} `json:"fill"`
}

func decode(body []byte) (Response, error) {
	var w wireResponse
	if err := json.Unmarshal(body, &w); err != nil {
		return Response{}, ErrUnavailable
	}
	out := Response{Bars: make([]BarStatus, 0, len(w.Bars)), WriteMode: w.WriteMode}
	if w.Fill != nil {
		out.Fill = w.Fill.State
		out.Inserted = w.Fill.Inserted
		out.Continuing = w.Fill.Continuing
		out.WriteError = w.Fill.WriteError != ""
	}
	for _, b := range w.Bars {
		t, err := time.Parse(time.RFC3339Nano, b.Time)
		if err != nil {
			return Response{}, ErrUnavailable
		}
		bs := BarStatus{Time: t.UTC(), Status: b.Status}
		if b.Open != nil && b.High != nil && b.Low != nil && b.Close != nil {
			bs.Bar = &Bar{Open: *b.Open, High: *b.High, Low: *b.Low, Close: *b.Close}
			if b.Volume != nil {
				bs.Bar.Volume = *b.Volume
			}
		}
		out.Bars = append(out.Bars, bs)
	}
	return out, nil
}
