// Package zonetest is a made-up exchange and an in-memory store for tests of
// the zone record. Every price in it is synthetic.
package zonetest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// scale is the number of price units in 1.
const scale = 10000

type bar struct{ o, h, l, c int64 }

// Request is one klines request the exchange answered.
type Request struct {
	Symbol, Interval string
	From, Until      time.Time // Until is exclusive
}

// Exchange answers GET /api/v3/klines from made-up minute bars. Hourly bars are
// the sums of their minutes, so both always describe the same trades.
type Exchange struct {
	// Now hides every bar that has not opened by then. Zero shows all.
	Now time.Time
	// Status, when it returns non-zero, is the status of that answer.
	Status func(Request) int

	mu       sync.Mutex
	minutes  map[string]map[int64]bar
	hidden   map[string]map[string]map[int64]bool // symbol, interval, open
	requests []Request
}

// NewExchange returns an exchange with no bars.
func NewExchange() *Exchange {
	return &Exchange{minutes: map[string]map[int64]bar{}, hidden: map[string]map[string]map[int64]bool{}}
}

// Requests returns the answered requests in order.
func (e *Exchange) Requests() []Request {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]Request(nil), e.requests...)
}

func price(s string) int64 {
	whole, part, _ := strings.Cut(s, ".")
	part += strings.Repeat("0", 4-len(part))
	v, err := strconv.ParseInt(whole+part, 10, 64)
	if err != nil || len(part) != 4 {
		panic("zonetest: price " + s)
	}
	return v
}

func text(v int64) string { return fmt.Sprintf("%d.%04d", v/scale, v%scale) }

func (e *Exchange) put(symbol string, open time.Time, b bar) {
	if b.l > min(b.o, b.c) || b.h < max(b.o, b.c) {
		panic(fmt.Sprintf("zonetest: bar %+v", b))
	}
	if e.minutes[symbol] == nil {
		e.minutes[symbol] = map[int64]bar{}
	}
	e.minutes[symbol][open.Unix()] = b
}

// Minute sets one minute.
func (e *Exchange) Minute(symbol string, open time.Time, o, h, l, c string) {
	e.put(symbol, open, bar{price(o), price(h), price(l), price(c)})
}

// Hour sets the sixty minutes of one hour: the price stays at o, falls to l at
// minute 20, rises to h at minute 40 and ends at c.
func (e *Exchange) Hour(symbol string, open time.Time, o, h, l, c string) {
	op, hi, lo, cl := price(o), price(h), price(l), price(c)
	for i := range 60 {
		b := bar{op, op, op, op}
		switch {
		case i == 20:
			b = bar{op, op, lo, lo}
		case i > 20 && i < 40:
			b = bar{lo, lo, lo, lo}
		case i == 40:
			b = bar{lo, hi, lo, hi}
		case i > 40 && i < 59:
			b = bar{hi, hi, hi, hi}
		case i == 59:
			b = bar{hi, hi, cl, cl}
		}
		e.put(symbol, open.Add(time.Duration(i)*time.Minute), b)
	}
}

// Flat sets every hour of [from, until) to one price.
func (e *Exchange) Flat(symbol string, from, until time.Time, p string) {
	for at := from; at.Before(until); at = at.Add(time.Hour) {
		e.Hour(symbol, at, p, p, p, p)
	}
}

// Walk fills [from, until) with a seeded random walk around 100 that now and
// then runs up, so that the rule finds zones of many shapes.
func (e *Exchange) Walk(symbol string, from, until time.Time, seed uint64) {
	r := rand.New(rand.NewPCG(seed, 10069))
	last, burst, drift := int64(100*scale), 0, 0.0
	for at := from; at.Before(until); at = at.Add(time.Minute) {
		if burst == 0 && r.IntN(360) == 0 {
			burst, drift = 40+r.IntN(100), (r.Float64()-0.4)*0.0012
		}
		step := r.NormFloat64() * 0.0016
		if burst > 0 {
			burst--
			step += drift
		}
		// Pull back to 100, so the price stays in range.
		step += 0.0004 * float64(100*scale-last) / float64(100*scale)
		next := last + int64(step*float64(last))
		b := bar{o: last, c: next}
		b.h = max(last, next) + int64(r.Float64()*0.0008*float64(last))
		b.l = min(last, next) - int64(r.Float64()*0.0008*float64(last))
		e.put(symbol, at, b)
		last = next
	}
}

// Hide removes one bar of an interval ("1m" or "1h") from the answers, without
// changing the other interval.
func (e *Exchange) Hide(symbol, interval string, open time.Time) {
	if e.hidden[symbol] == nil {
		e.hidden[symbol] = map[string]map[int64]bool{}
	}
	if e.hidden[symbol][interval] == nil {
		e.hidden[symbol][interval] = map[int64]bool{}
	}
	e.hidden[symbol][interval][open.Unix()] = true
}

// Show undoes Hide.
func (e *Exchange) Show(symbol, interval string, open time.Time) {
	delete(e.hidden[symbol][interval], open.Unix())
}

// RoundTrip answers one klines request as the public API does.
func (e *Exchange) RoundTrip(req *http.Request) (*http.Response, error) {
	q := req.URL.Query()
	step := map[string]time.Duration{"1m": time.Minute, "1h": time.Hour}[q.Get("interval")]
	startMs, err1 := strconv.ParseInt(q.Get("startTime"), 10, 64)
	endMs, err2 := strconv.ParseInt(q.Get("endTime"), 10, 64)
	limit, err3 := strconv.Atoi(q.Get("limit"))
	if req.Method != http.MethodGet || req.URL.Path != "/api/v3/klines" || step == 0 || err1 != nil || err2 != nil || err3 != nil || limit > 500 {
		return answer(http.StatusBadRequest, nil), nil
	}
	symbol := q.Get("symbol")
	asked := Request{symbol, q.Get("interval"), time.UnixMilli(startMs).UTC(), time.UnixMilli(endMs + 1).UTC()}

	e.mu.Lock()
	defer e.mu.Unlock()
	e.requests = append(e.requests, asked)
	if e.Status != nil {
		if status := e.Status(asked); status != 0 {
			return answer(status, nil), nil
		}
	}
	rows := [][]any{}
	for at := asked.From; at.Before(asked.Until) && len(rows) < limit; at = at.Add(step) {
		if !e.Now.IsZero() && !at.Before(e.Now) || e.hidden[symbol][asked.Interval][at.Unix()] {
			continue
		}
		var sum bar
		found := false
		for m := at; m.Before(at.Add(step)); m = m.Add(time.Minute) {
			b, ok := e.minutes[symbol][m.Unix()]
			if !ok || !e.Now.IsZero() && !m.Before(e.Now) {
				continue
			}
			if !found {
				sum, found = b, true
				continue
			}
			sum.h, sum.l, sum.c = max(sum.h, b.h), min(sum.l, b.l), b.c
		}
		if found {
			rows = append(rows, []any{at.UnixMilli(), text(sum.o), text(sum.h), text(sum.l), text(sum.c), "1", at.Add(step).UnixMilli() - 1})
		}
	}
	body, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	return answer(http.StatusOK, body), nil
}

func answer(status int, body []byte) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body))}
}
