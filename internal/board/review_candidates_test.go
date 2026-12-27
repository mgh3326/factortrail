package board

import (
	"context"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/topdown"
)

func TestReviewCandidateFirstTouchAndWickBoundaries(t *testing.T) {
	price := func(text string) *big.Rat {
		p, ok := exactPrice(text)
		if !ok {
			t.Fatalf("bad fixture price %q", text)
		}
		return p
	}
	touch := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	window := reviewWindow{touch, touch.Add(48 * time.Hour)}
	gap := fairValueGap{Bull: true, Bottom: price("46222"), Top: price("46804"), State: fvgTouchedMid}
	gap.First[fvgTouchedTop] = touch
	gap.First[fvgTouchedMid] = touch.Add(4 * time.Hour)
	for _, tc := range []struct {
		name, wick string
		lag        time.Duration
		want       int
	}{
		{"example", "45900", time.Hour, 1},
		{"inclusive edges", "45640", 24 * time.Hour, 1},
		{"same open", "46804", 0, 1},
		{"wick too low", "45639.99", time.Hour, 0},
		{"wick too high", "46804.01", time.Hour, 0},
		{"before touch", "45900", -time.Second, 0},
		{"over 24 hours", "45900", 24*time.Hour + time.Second, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sweep := liquiditySweep{at: touch.Add(tc.lag), level: liquidityLevel{price: price("46000")},
				entry: price("47000"), stop: price(tc.wick)}
			got := combineReviewCandidates(window, []fairValueGap{gap}, nil, []liquiditySweep{sweep})
			if len(got) != tc.want {
				t.Fatalf("candidates = %v, want %d", got, tc.want)
			}
			if tc.want > 0 && (!got[0].Bull || !got[0].Touch.Equal(touch) || got[0].Sweep.entry.Cmp(got[0].Sweep.level.price) <= 0) {
				t.Fatalf("wrong long candidate: %+v", got[0])
			}
		})
	}
	if got := combineReviewCandidates(reviewWindow{touch.Add(time.Hour), window.To}, []fairValueGap{gap}, nil,
		[]liquiditySweep{{at: touch.Add(5 * time.Hour), stop: price("45900")}}); len(got) != 0 {
		t.Fatalf("a later touch replaced the true first touch: %v", got)
	}
}

func TestReviewCandidateShortOrderBlock(t *testing.T) {
	touch := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	low, _ := exactPrice("100")
	high, _ := exactPrice("110")
	wick, _ := exactPrice("120")
	tooHigh, _ := exactPrice("120.01")
	block := orderBlock{Bottom: low, Top: high, State: obStopped,
		Ladder: [3]obLevel{{TouchedAt: touch.Add(2 * time.Hour)}, {}, {TouchedAt: touch}}}
	at := touch.Add(time.Hour)
	sweeps := []liquiditySweep{
		{at: at, stop: wick}, // wrong direction
		{at: at, level: liquidityLevel{high: true}, stop: tooHigh},
		{at: at, level: liquidityLevel{high: true}, stop: wick},
	}
	got := combineReviewCandidates(reviewWindow{touch, at}, nil, []orderBlock{block}, sweeps)
	if len(got) != 1 || got[0].Kind != "ob" || got[0].Bull || !got[0].Touch.Equal(touch) || got[0].State != obStopped {
		t.Fatalf("want one short OB from first ladder touch, got %+v", got)
	}
}

func TestReviewFilterDefaultsAndPracticeLink(t *testing.T) {
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, kst)
	filter, ok := parseReviewFilter(nil, now)
	defaultLower := "1h"
	if topdown.Step(reviewMarket, "15m") > 0 {
		defaultLower = "15m"
	}
	if !ok || filter.Higher != "4h" || filter.Lower != defaultLower || filter.Direction != "both" || filter.Kind != "both" ||
		filter.From.In(kst).Format(practiceDateTime) != "2026-12-20T21:00" ||
		filter.To.In(kst).Format(practiceDateTime) != "2026-12-21T09:00" {
		t.Fatalf("wrong default filter: %+v", filter)
	}
	sweep := time.Date(2026, 12, 21, 7, 0, 0, 0, kst)
	link, err := url.Parse(reviewPracticeLink("BTCUSDT", defaultLower, sweep))
	if err != nil {
		t.Fatal(err)
	}
	q := link.Query()
	wantStart := sweep.Add(-topdown.Step(reviewMarket, defaultLower)).Format(practiceDateTime)
	if link.Path != "/symbol/chart" || q.Get("practice") != "1" || q.Get("market") != "binance" ||
		q.Get("symbol") != "BTCUSDT" || q.Get("tf") != defaultLower ||
		q.Get("cutoff") != strconv.FormatInt(sweep.Unix(), 10) || q.Get("start") != wantStart {
		t.Fatalf("wrong practice link: %s", link)
	}
}

type reviewCutoffSource struct {
	BinanceSource
	bars []binancepublic.Kline
}

func (s reviewCutoffSource) ClosedUntil(context.Context, string, string, time.Time, int) ([]binancepublic.Kline, error) {
	return s.bars, nil
}

func TestReviewBarClosingAfterReadIsExcluded(t *testing.T) {
	prior := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	candle := func(at time.Time) binancepublic.Kline {
		return binancepublic.Kline{Open: at, Close: at.Add(time.Hour), O: "46250", H: "47100", L: "45900", C: "47000"}
	}
	open := prior.Add(time.Hour)
	s := server{binance: reviewCutoffSource{bars: []binancepublic.Kline{candle(prior), candle(open)}}}
	read := open.Add(59 * time.Minute)
	bars, err := s.reviewBars(context.Background(), "BTCUSDT", "1h", prior, reviewClose(read, read, time.Hour))
	if err != nil || len(bars) != 1 || !bars[0].At.Equal(prior) {
		t.Fatalf("read before close returned %v, %v", bars, err)
	}
	read = open.Add(time.Hour)
	bars, err = s.reviewBars(context.Background(), "BTCUSDT", "1h", prior, reviewClose(read, read, time.Hour))
	if err != nil || len(bars) != 2 || !bars[1].At.Equal(open) {
		t.Fatalf("read at close returned %v, %v", bars, err)
	}
}

type reviewBudgetSource struct {
	BinanceSource
	reads   atomic.Int32
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *reviewBudgetSource) ClosedUntil(ctx context.Context, symbol, tf string, cutoff time.Time, _ int) ([]binancepublic.Kline, error) {
	s.reads.Add(1)
	if s.started != nil && symbol == "BTCUSDT" && tf == "4h" && cutoff.Hour() == 16 {
		s.once.Do(func() { close(s.started) })
		select {
		case <-s.release:
		case <-ctx.Done():
		}
	}
	return nil, errors.New("fixture read ended")
}

func TestReviewRejectsWindowsExceedingBarBudgetBeforeReads(t *testing.T) {
	feed := &reviewBudgetSource{}
	h, err := New(nil, WithBinance(feed))
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	h.ServeHTTP(response, httptest.NewRequest("GET", "/review-candidates?from=2024-01-01T00:00:00Z&to=2025-01-01T00:00:00Z&higher=4h&lower=1h", nil))
	if response.Code != http.StatusBadRequest || feed.reads.Load() != 0 {
		t.Fatalf("wide request returned HTTP %d after %d reads", response.Code, feed.reads.Load())
	}
}

func TestReviewRejectsAnotherScanWhileOneIsActive(t *testing.T) {
	feed := &reviewBudgetSource{started: make(chan struct{}), release: make(chan struct{})}
	h, err := New(nil, WithBinance(feed))
	if err != nil {
		t.Fatal(err)
	}
	const path = "/review-candidates?from=2025-12-20T12:00:00Z&higher=4h&lower=1h&to=2025-12-20T"
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path+"15:00:00Z", nil))
	}()
	defer func() {
		close(feed.release)
		<-done
	}()
	select {
	case <-feed.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first scan did not start")
	}
	response := httptest.NewRecorder()
	h.ServeHTTP(response, httptest.NewRequest("GET", path+"19:00:00Z", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("concurrent distinct window returned HTTP %d, want 503", response.Code)
	}
}

type reviewScanSource struct {
	BinanceSource
	reads   atomic.Int32
	block   chan struct{}
	healthy string
}

func (s *reviewScanSource) ClosedUntil(ctx context.Context, symbol, tf string, end time.Time, count int) ([]binancepublic.Kline, error) {
	s.reads.Add(1)
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if symbol != s.healthy {
		if symbol == "ETHUSDT" {
			return nil, nil
		}
		return nil, errors.New("unavailable")
	}
	step := topdown.Step(reviewMarket, tf)
	bars := make([]binancepublic.Kline, count)
	for i := range bars {
		at := end.Add(-time.Duration(count-i) * step)
		bars[i] = binancepublic.Kline{Open: at, Close: at.Add(step), O: "10", H: "11", L: "9", C: "10"}
	}
	return bars, nil
}

func reviewRequest(h http.Handler, hour string) *httptest.ResponseRecorder {
	const path = "/review-candidates?from=1999-12-20T08:00:00Z&higher=4h&lower=1h&to=1999-12-20T"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", path+hour+":00:00Z", nil))
	return w
}

func TestReviewBusyPreservesFullCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		feed := &reviewScanSource{healthy: "BTCUSDT"}
		h, err := New(nil, WithBinance(feed), func(s *server) { s.reviews.scans.Max = 2 })
		if err != nil {
			t.Fatal(err)
		}
		stored := []string{"08", "09"}
		for _, hour := range stored {
			if w := reviewRequest(h, hour); w.Code != http.StatusOK {
				t.Fatalf("warming %s returned %d, %.160s", hour, w.Code, w.Body.String())
			}
		}
		feed.block = make(chan struct{})
		defer close(feed.block)
		go reviewRequest(h, "15")
		synctest.Wait()
		reads := feed.reads.Load()
		w := reviewRequest(h, "19")
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), errReviewBusy.Error()) {
			t.Fatalf("busy window returned %d, %.160s", w.Code, w.Body)
		}
		for _, hour := range stored {
			if w := reviewRequest(h, hour); w.Code != http.StatusOK {
				t.Errorf("stored window %s returned %d", hour, w.Code)
			}
		}
		if feed.reads.Load() != reads {
			t.Error("busy or stored windows caused new reads")
		}
	})
}

func TestReviewAllFailedWaitersRetryAndCachePartialScan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		feed := &reviewScanSource{block: make(chan struct{})}
		h, err := New(nil, WithBinance(feed))
		if err != nil {
			t.Fatal(err)
		}
		responses := make(chan *httptest.ResponseRecorder, 2)
		for range 2 {
			go func() { responses <- reviewRequest(h, "15") }()
			synctest.Wait()
		}
		close(feed.block)
		for range 2 {
			w := <-responses
			body := w.Body.String()
			if w.Code != http.StatusServiceUnavailable || !strings.HasPrefix(body, "모든 종목의 봉을 읽지 못했습니다. 잠시 후 다시 시도하세요.") ||
				strings.Count(body, "4h · 바이낸스 현물 봉을 불러오지 못했습니다") != 1 ||
				strings.Count(body, "4h · 선택 기간의 마감 봉이 부족합니다") != 1 {
				t.Errorf("failed scan returned %d, body prefix %.160s", w.Code, body)
			}
		}
		if got := int(feed.reads.Load()); got != len(zoneBinanceSymbols) {
			t.Fatalf("shared scan used %d reads", got)
		}
		feed.healthy = "BTCUSDT"
		w := reviewRequest(h, "15")
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.Contains(body, "조건에 맞는 복기 후보가 없습니다.") ||
			strings.Count(body, "<td>4h · ") != len(zoneBinanceSymbols)-1 {
			t.Fatalf("partial scan returned %d without expected failure rows", w.Code)
		}
		reads := feed.reads.Load()
		if again := reviewRequest(h, "15"); again.Code != http.StatusOK || again.Body.String() != body || feed.reads.Load() != reads {
			t.Fatal("partial scan was not reused")
		}
	})
}

func TestReviewZoneDetectorsStopOnCancellation(t *testing.T) {
	t.Run("FVG touch walk", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		bars := fvgBarsOf(t, fvgA...)
		gap := fairValueGapsV1(bars, nil)[0]
		touch := fvgBarsOf(t, obCandle{"12", "13", "11", "12"})[0]
		touch.OpenAt, touch.CloseAt = obTime(3), obTime(4)
		gap.walk(ctx, []fvgBar{touch})
		if !gap.First[fvgTouchedTop].IsZero() {
			t.Fatal("canceled walk recorded a touch")
		}
	})
	t.Run("OB formation loop", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		in := obInputOf(obBarsOf(t, obBox, obEngulf, obBox, obEngulf))
		reads := 0
		in.tickAt = func(int) *big.Rat {
			reads++
			cancel()
			return in.tick
		}
		if blocks := orderBlocksV1Context(ctx, in); len(blocks) != 0 || reads != 1 {
			t.Fatalf("got %d partial blocks and %d pairs processed after cancellation", len(blocks), reads)
		}
	})
}
