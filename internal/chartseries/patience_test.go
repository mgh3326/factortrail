package chartseries

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

func patientQuery() Request {
	start := at("2026-12-10T01:00:00Z")
	return Request{Market: "crypto", Symbol: "KRW-BTC", TF: "1h", From: start, Until: start.Add(2 * time.Hour), AsOf: start.Add(2 * time.Hour), Patience: 40 * time.Millisecond}
}

// hourAPI answers one confirmed minute per hour once gate is closed.
func hourAPI(gate <-chan struct{}) apiFunc {
	return func(ctx context.Context, query chartapi.Query) (chartapi.Response, error) {
		select {
		case <-gate:
		case <-ctx.Done():
			return chartapi.Response{}, chartapi.ErrUnavailable
		}
		var rows []chartapi.BarStatus
		for m := query.From; m.Before(query.To); m = m.Add(time.Minute) {
			b := chartapi.BarStatus{Time: m, Status: chartapi.StatusNoTrade}
			if m.Minute() == 0 {
				b.Status, b.Bar = chartapi.StatusConfirmed, &chartapi.Bar{Open: "1", High: "3", Low: "1", Close: "2", Volume: "0.1"}
			}
			rows = append(rows, b)
		}
		return chartapi.Response{Bars: rows}, nil
	}
}

func storedBars(q Request) Result {
	return Result{Source: Database, Bars: []Bar{{Row: Row{At: q.From, Venue: "upbit", Close: "9"}}}}
}

func TestPatientReadServesStoredBarsWhileTheAPIIsSlow(t *testing.T) {
	q, gate := patientQuery(), make(chan struct{})
	src := Readers{API: hourAPI(gate),
		Stored: storedFunc(func(context.Context, Request) (Result, error) { return storedBars(q), nil })}
	start := time.Now()
	out, err := src.ReadChart(context.Background(), q)
	if err != nil || out.Source != Database || len(out.Bars) != 1 || out.Later == nil {
		t.Fatalf("source=%s bars=%d later=%v err=%v", out.Source, len(out.Bars), out.Later != nil, err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("stored bars took %s", took)
	}
	// The API read goes on and yields the series it would have answered.
	close(gate)
	select {
	case later, ok := <-out.Later:
		if !ok || later.Source != Fillwire || len(later.Bars) == 0 {
			t.Errorf("later ok=%v %+v", ok, later)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the API series never arrived")
	}
}

func TestPatientReadPrefersAQuickAPIAndReadsNothingElse(t *testing.T) {
	gate := make(chan struct{})
	close(gate)
	var stored atomic.Int32
	src := Readers{API: hourAPI(gate),
		Stored: storedFunc(func(context.Context, Request) (Result, error) {
			stored.Add(1)
			return Result{}, errors.New("unexpected")
		})}
	q := patientQuery()
	q.Patience = time.Minute
	out, err := src.ReadChart(context.Background(), q)
	if err != nil || out.Source != Fillwire || out.Later != nil || stored.Load() != 0 {
		t.Fatalf("source=%s later=%v stored reads=%d err=%v", out.Source, out.Later != nil, stored.Load(), err)
	}
}

// A symbol the database does not hold still waits for the API: an early answer
// is only ever one with bars.
func TestPatientReadWaitsForTheAPIWhenNothingIsStored(t *testing.T) {
	gate := make(chan struct{})
	src := Readers{API: hourAPI(gate),
		Stored: storedFunc(func(context.Context, Request) (Result, error) { return Result{Source: Database}, nil })}
	time.AfterFunc(60*time.Millisecond, func() { close(gate) })
	out, err := src.ReadChart(context.Background(), patientQuery())
	if err != nil || out.Source != Fillwire || len(out.Bars) == 0 {
		t.Fatalf("source=%s bars=%d err=%v", out.Source, len(out.Bars), err)
	}
}

// Stored bars the caller cannot draw are not served early.
func TestPatientReadWaitsWhenTheStoredBarsAreNotUsable(t *testing.T) {
	q, gate := patientQuery(), make(chan struct{})
	unusable := func(Result) bool { return false }
	q.Usable = &unusable
	src := Readers{API: hourAPI(gate),
		Stored: storedFunc(func(context.Context, Request) (Result, error) { return storedBars(q), nil })}
	time.AfterFunc(120*time.Millisecond, func() { close(gate) })
	out, err := src.ReadChart(context.Background(), q)
	if err != nil || out.Source != Fillwire || out.Later != nil {
		t.Fatalf("source=%s later=%v err=%v", out.Source, out.Later != nil, err)
	}
}
