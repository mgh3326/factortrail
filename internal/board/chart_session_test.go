package board

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

type sessionAPI struct {
	mu      sync.Mutex
	calls   []chartapi.Query
	err     error
	respond func(chartapi.Query) chartapi.Response
}

func (s *sessionAPI) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, q)
	if s.err != nil {
		return chartapi.Response{}, s.err
	}
	if s.respond != nil {
		return s.respond(q), nil
	}
	return chartapi.Response{}, nil
}

func (s *sessionAPI) seen() []chartapi.Query {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]chartapi.Query(nil), s.calls...)
}

type sessionStored struct {
	mu   sync.Mutex
	bars []chartseries.Bar
}

func (s *sessionStored) ReadChart(_ context.Context, _ chartseries.Request) (chartseries.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return chartseries.Result{Source: chartseries.Database, Bars: append([]chartseries.Bar(nil), s.bars...)}, nil
}

type sessionListing struct{}

func (sessionListing) ReadListingVenue(context.Context, string) (string, error) { return "NYSE", nil }

func sessionMinuteBars(start time.Time, close string) []chartapi.BarStatus {
	var out []chartapi.BarStatus
	for i := range 60 {
		b := chartapi.Bar{Open: close, High: close, Low: close, Close: close, Volume: "1"}
		out = append(out, chartapi.BarStatus{
			Time: start.Add(time.Duration(i) * time.Minute), Status: chartapi.StatusConfirmed, Bar: &b,
		})
	}
	return out
}

// Times of a normal US session on 2025-12-30, inside chartHandlerFor's window.
var (
	sessionPreAt     = time.Date(2025, 12, 30, 10, 0, 0, 0, time.UTC)
	sessionRegularAt = time.Date(2025, 12, 30, 14, 30, 0, 0, time.UTC)
	sessionPostAt    = time.Date(2025, 12, 30, 21, 0, 0, 0, time.UTC)
	sessionDayAt     = time.Date(2025, 12, 30, 2, 0, 0, 0, time.UTC)
)

func sessionUSBar(at time.Time, venue, segment, close string) chartseries.Bar {
	return chartseries.Bar{
		Row: chartseries.Row{At: at, Venue: venue, Segment: segment,
			Open: close, High: close, Low: close, Close: close, Volume: "1"},
		End: at.Add(time.Hour), Complete: true,
	}
}

func sessionHandler(t *testing.T, api *sessionAPI, stored *sessionStored, extra ...Option) http.Handler {
	t.Helper()
	var storedSource chartseries.Source
	if stored != nil {
		storedSource = stored
	}
	readers := chartseries.Readers{API: api, Stored: storedSource, Listing: sessionListing{}}
	return chartHandlerFor(t, newChartUpstream(t), &fixture{}, append([]Option{WithChart(readers)}, extra...)...)
}

var chartDataURLAttr = regexp.MustCompile(`data-data-url="([^"]+)"`)

func chartAttribute(t *testing.T, body, attr string) string {
	t.Helper()
	m := regexp.MustCompile(attr + `="([^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no %s attribute in the chart page", attr)
	}
	return html.UnescapeString(m[1])
}

func chartSwitchQueries(t *testing.T, body string) []url.Values {
	t.Helper()
	var out []url.Values
	for _, m := range chartTFLink.FindAllStringSubmatch(body, -1) {
		u, err := url.Parse(html.UnescapeString(m[1]))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, u.Query())
	}
	return out
}

// Acceptance 1: a US 1h chart without session asks only the regular series and
// draws the regular bars.
func TestUSChartDefaultAsksOnlyRegularSeries(t *testing.T) {
	api := &sessionAPI{respond: func(chartapi.Query) chartapi.Response {
		return chartapi.Response{Bars: append(sessionMinuteBars(sessionPreAt, "910"), sessionMinuteBars(sessionRegularAt, "900")...)}
	}}
	stored := &sessionStored{bars: []chartseries.Bar{sessionUSBar(sessionRegularAt, "NYSE", "US_REGULAR", "901")}}
	h := sessionHandler(t, api, stored)
	body := request(t, h, http.MethodGet, "/symbol/chart?market=us&symbol=AAPL&tf=1h", true, http.StatusOK)
	calls := api.seen()
	if len(calls) == 0 {
		t.Fatal("no chart API calls")
	}
	for _, q := range calls {
		if q.Venue != "NYSE" || q.Session != "" || q.Symbol != "AAPL" {
			t.Errorf("queried %s/%q, want only NYSE regular", q.Venue, q.Session)
		}
	}
	d := chartJSON(t, body)
	closes := map[string]int{}
	for _, b := range d.Bars {
		if b.C != "" {
			closes[b.C]++
		}
	}
	if closes["900"] != 1 || closes["910"] != 0 {
		t.Fatalf("drawn closes = %v, want only the regular close 900", closes)
	}
}

// Acceptance 2: session=pre and session=post ask only that series and draw only
// its bars.
func TestUSChartPreAndPostAskAndDrawOnlyThatSession(t *testing.T) {
	for _, tc := range []struct {
		session, query, close string
	}{
		{"pre", "pre", "910"},
		{"post", "post", "920"},
	} {
		t.Run(tc.session, func(t *testing.T) {
			api := &sessionAPI{respond: func(q chartapi.Query) chartapi.Response {
				bars := append(sessionMinuteBars(sessionPreAt, "910"), sessionMinuteBars(sessionRegularAt, "900")...)
				return chartapi.Response{Bars: append(bars, sessionMinuteBars(sessionPostAt, "920")...)}
			}}
			stored := &sessionStored{}
			h := sessionHandler(t, api, stored)
			body := request(t, h, http.MethodGet, "/symbol/chart?market=us&symbol=AAPL&tf=1h&session="+tc.query, true, http.StatusOK)
			for _, q := range api.seen() {
				if q.Venue != "NYSE" || q.Session != tc.query {
					t.Errorf("queried %s/%q, want only NYSE %s", q.Venue, q.Session, tc.query)
				}
			}
			d := chartJSON(t, body)
			closes := map[string]int{}
			for _, b := range d.Bars {
				if b.C != "" {
					closes[b.C]++
				}
			}
			if closes[tc.close] != 1 || len(closes) != 1 {
				t.Fatalf("drawn closes = %v, want only %s", closes, tc.close)
			}
		})
	}
}

// Acceptance 3: day reads stored first, picks TOSS_INTEGRATED with no API
// call, and otherwise uses the day code with stored KIS_DAY as fallback.
func TestUSChartDaySourceRule(t *testing.T) {
	t.Run("stored TOSS_INTEGRATED wins with no API call", func(t *testing.T) {
		api := &sessionAPI{respond: func(chartapi.Query) chartapi.Response {
			return chartapi.Response{Bars: sessionMinuteBars(sessionDayAt, "999")}
		}}
		stored := &sessionStored{bars: []chartseries.Bar{
			sessionUSBar(sessionDayAt, "TOSS_INTEGRATED", "US_DAY", "777"),
			sessionUSBar(sessionDayAt, "KIS_DAY", "US_DAY", "888"),
		}}
		h := sessionHandler(t, api, stored)
		body := request(t, h, http.MethodGet, "/symbol/chart?market=us&symbol=AAPL&tf=1h&session=day", true, http.StatusOK)
		if calls := api.seen(); len(calls) != 0 {
			t.Fatalf("chart API called %d times for stored TOSS_INTEGRATED: %+v", len(calls), calls)
		}
		requireText(t, body, "주간장 · 통합")
		d := chartJSON(t, body)
		closes := map[string]int{}
		for _, b := range d.Bars {
			if b.C != "" {
				closes[b.C]++
			}
		}
		if closes["777"] != 1 || len(closes) != 1 {
			t.Fatalf("drawn closes = %v, want only TOSS_INTEGRATED 777", closes)
		}
	})

	t.Run("no TOSS in window uses day code and ignores stored KIS_DAY", func(t *testing.T) {
		api := &sessionAPI{respond: func(q chartapi.Query) chartapi.Response {
			if q.Venue != "BAY" || q.Session != "" {
				t.Errorf("queried %s/%q, want day code BAY", q.Venue, q.Session)
			}
			return chartapi.Response{Bars: sessionMinuteBars(sessionDayAt, "999")}
		}}
		stored := &sessionStored{bars: []chartseries.Bar{
			sessionUSBar(sessionDayAt, "KIS_DAY", "US_DAY", "888"),
			sessionUSBar(time.Date(2025, 11, 3, 2, 0, 0, 0, time.UTC), "TOSS_INTEGRATED", "US_DAY", "777"),
		}}
		h := sessionHandler(t, api, stored)
		body := request(t, h, http.MethodGet, "/symbol/chart?market=us&symbol=AAPL&tf=1h&session=day", true, http.StatusOK)
		if calls := api.seen(); len(calls) == 0 {
			t.Fatal("day code API not called without a TOSS_INTEGRATED bar in the window")
		}
		requireText(t, body, "주간장 · 블루오션 한 곳")
		d := chartJSON(t, body)
		closes := map[string]int{}
		for _, b := range d.Bars {
			if b.C != "" {
				closes[b.C]++
			}
		}
		if closes["999"] != 1 || len(closes) != 1 {
			t.Fatalf("drawn closes = %v, want only the day-code 999", closes)
		}
	})

	t.Run("API empty falls back to stored KIS_DAY", func(t *testing.T) {
		api := &sessionAPI{respond: func(chartapi.Query) chartapi.Response { return chartapi.Response{} }}
		outside := time.Date(2025, 11, 3, 2, 0, 0, 0, time.UTC)
		stored := &sessionStored{bars: []chartseries.Bar{
			sessionUSBar(sessionDayAt, "KIS_DAY", "US_DAY", "888"),
			sessionUSBar(outside, "TOSS_INTEGRATED", "US_DAY", "777"),
		}}
		h := sessionHandler(t, api, stored)
		body := request(t, h, http.MethodGet, "/symbol/chart?market=us&symbol=AAPL&tf=1h&session=day", true, http.StatusOK)
		requireText(t, body, "주간장 · 블루오션 한 곳")
		d := chartJSON(t, body)
		closes := map[string]int{}
		for _, b := range d.Bars {
			if b.C != "" {
				closes[b.C]++
			}
		}
		if closes["888"] != 1 || len(closes) != 1 {
			t.Fatalf("drawn closes = %v, want only stored KIS_DAY 888", closes)
		}
	})
}

// Acceptance 4: two sessions of the same symbol, timeframe and window do not
// share a cached chart read.
func TestUSChartSessionsDoNotShareCache(t *testing.T) {
	api := &sessionAPI{respond: func(q chartapi.Query) chartapi.Response {
		switch q.Session {
		case "pre":
			return chartapi.Response{Bars: sessionMinuteBars(sessionPreAt, "910")}
		case "post":
			return chartapi.Response{Bars: sessionMinuteBars(sessionPostAt, "920")}
		default:
			return chartapi.Response{Bars: sessionMinuteBars(sessionRegularAt, "900")}
		}
	}}
	h := sessionHandler(t, api, &sessionStored{})
	regular := chartJSON(t, request(t, h, http.MethodGet, "/symbol/chart?market=us&symbol=AAPL&tf=1h", true, http.StatusOK))
	pre := chartJSON(t, request(t, h, http.MethodGet, "/symbol/chart?market=us&symbol=AAPL&tf=1h&session=pre", true, http.StatusOK))
	firstClose := func(d chartData) string {
		for _, b := range d.Bars {
			if b.C != "" {
				return b.C
			}
		}
		return ""
	}
	if firstClose(regular) != "900" || firstClose(pre) != "910" {
		t.Fatalf("cached reads: regular=%q pre=%q, want 900 and 910", firstClose(regular), firstClose(pre))
	}
}

// Acceptance 5: session chips render only for US intraday, URLs keep the
// session, and an unknown value is regular.
func TestUSChartSessionChipsAndURLs(t *testing.T) {
	api := &sessionAPI{respond: func(q chartapi.Query) chartapi.Response {
		return chartapi.Response{Bars: append(sessionMinuteBars(sessionPreAt, "910"), sessionMinuteBars(sessionRegularAt, "900")...)}
	}}
	h := sessionHandler(t, api, &sessionStored{})
	body := request(t, h, http.MethodGet, "/symbol/chart?market=us&symbol=AAPL&tf=1h&session=pre", true, http.StatusOK)
	requireText(t, body, `class="chart-session"`, "정규장", "프리장", "애프터장", "주간장")
	dataURL, err := url.Parse(chartAttribute(t, body, "data-data-url"))
	if err != nil {
		t.Fatal(err)
	}
	if got := dataURL.Query().Get("session"); got != "pre" {
		t.Errorf("poll data URL session = %q, want pre", got)
	}
	for _, q := range chartSwitchQueries(t, body) {
		if got := q.Get("session"); got != "pre" {
			t.Errorf("timeframe URL session = %q, want pre: %v", got, q)
		}
	}
	if !strings.Contains(body, "session=pre") {
		t.Fatal("page carries no session=pre URL")
	}

	// KR, crypto, US 1d and practice charts have no session chips and ignore
	// the query value.
	for _, tc := range []struct {
		name string
		path string
	}{
		{"kr", "/symbol/chart?market=kr&symbol=005930&tf=1h&session=pre"},
		{"crypto", "/symbol/chart?market=upbit&symbol=KRW-BTC&tf=1h&session=pre"},
		{"us 1d", "/symbol/chart?market=us&symbol=AAPL&tf=1d&session=pre"},
		{"practice", "/symbol/chart?market=us&symbol=AAPL&tf=1h&practice=1&session=pre"},
	} {
		page := request(t, h, http.MethodGet, tc.path, true, http.StatusOK)
		rejectText(t, page, `class="chart-session"`)
	}
	for _, q := range api.seen() {
		if q.Market == "us" && q.Interval == chartapi.Interval1d && q.Session != "" {
			t.Errorf("US 1d queried session %q", q.Session)
		}
	}

	api.calls = nil
	bogus := request(t, h, http.MethodGet, "/symbol/chart?market=us&symbol=AAPL&tf=1h&session=bogus", true, http.StatusOK)
	for _, q := range api.seen() {
		if q.Venue != "NYSE" || q.Session != "" {
			t.Errorf("bogus session queried %s/%q, want regular there", q.Venue, q.Session)
		}
	}
	requireText(t, bogus, `class="active" aria-current="true">정규장</a>`)
	d := chartJSON(t, bogus)
	for _, b := range d.Bars {
		if b.C == "900" {
			return
		}
	}
	t.Fatalf("bogus session did not draw the regular bars: %+v", d.Bars)
}

// Acceptance 6: an empty session shows the no-bars state and keeps the chips.
func TestEmptySessionKeepsChipsAndNoBarsState(t *testing.T) {
	api := &sessionAPI{respond: func(chartapi.Query) chartapi.Response { return chartapi.Response{} }}
	stored := &sessionStored{}
	h := sessionHandler(t, api, stored)
	body := request(t, h, http.MethodGet, "/symbol/chart?market=us&symbol=AAPL&tf=1h&session=pre", true, http.StatusOK)
	requireText(t, body, "미수집/불명 · 이 구간의 저장 봉이 없습니다", `class="chart-session"`, "정규장", "프리장", "애프터장", "주간장")
	rejectText(t, body, `class="chart-canvas"`)
}

// A failed API read is still an error, not a cache-shared result across
// sessions.
func TestChartSessionAPIErrorStaysAnError(t *testing.T) {
	api := &sessionAPI{err: errors.New("fixture read failed")}
	h := sessionHandler(t, api, nil)
	body := request(t, h, http.MethodGet, "/symbol/chart?market=us&symbol=AAPL&tf=1h&session=pre", true, http.StatusOK)
	requireText(t, body, "차트 봉을 불러오지 못했습니다", `class="chart-session"`)
}
