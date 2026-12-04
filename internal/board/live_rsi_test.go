package board

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/collectionusage"
	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestCalculateLiveRSIMatchesWilderFixture(t *testing.T) {
	base := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	bars := make([]MinuteBar, 0, 15)
	for i := 0; i < 14; i++ {
		bars = append(bars, MinuteBar{At: base.Add(time.Duration(i)*5*time.Minute + 4*time.Minute), Venue: "KRX", Close: float64(i + 1)})
	}
	bars = append(bars, MinuteBar{At: base.Add(14*5*time.Minute + 4*time.Minute), Venue: "KRX", Close: 13})
	got := calculateLiveRSI("kr", bars, base.Add(15*5*time.Minute))
	if len(got) != 1 || got[0].Value == nil {
		t.Fatalf("result = %#v, want one RSI value", got)
	}
	const want = 88.9372033875828
	if math.Abs(*got[0].Value-want) > 1e-9 {
		t.Fatalf("RSI = %.15f, want %.15f", *got[0].Value, want)
	}
}

func TestCalculateLatestRSICombinesEndpointAndStoredBarsByVenueSession(t *testing.T) {
	base := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	closes := make([]float64, 15)
	for i := range closes {
		closes[i] = float64(i + 1)
	}
	closes[14] = 13
	var stored []MinuteBar
	var returned []at.LatestPricePoint
	for i := 0; i < 75; i++ {
		closeValue := closes[i/5]
		barAt := base.Add(time.Duration(i) * time.Minute)
		if i < 45 {
			stored = append(stored, MinuteBar{At: barAt, Venue: "KRX", Session: "KRX_REGULAR", Close: closeValue})
			continue
		}
		returned = append(returned, at.LatestPricePoint{
			Venue: "KRX", Session: "KRX_REGULAR", Source: "KIS", MarketTime: barAt,
			Close: json.RawMessage([]byte(fmt.Sprintf("%g", closeValue))),
		})
	}
	result := latestPriceResult{
		Key:    at.MinuteRequestKey{Market: "kr", Symbol: "005930", Venue: "KRX", Session: "KRX_REGULAR"},
		Result: &at.LatestMinutesResult{Bars: returned},
	}
	got := calculateLatestRSI("kr", []latestPriceResult{result}, stored, base.Add(75*time.Minute))
	if len(got) != 2 || got[0].Timeframe != "1m" || got[1].Timeframe != "5m" {
		t.Fatalf("latest RSI = %#v, want ordered 1m and 5m values", got)
	}
	const want5m = 88.9372033875828
	if got[1].Value == nil || math.Abs(*got[1].Value-want5m) > 1e-9 {
		t.Fatalf("5m RSI = %#v, want %.13f", got[1].Value, want5m)
	}
	if got[0].Count != 75 || got[1].Count != 15 || got[0].Source != "KIS + 저장 분봉" || got[1].Source != "KIS + 저장 분봉" {
		t.Fatalf("combined bar metadata = %#v", got)
	}
	wantLast := base.Add(74 * time.Minute)
	if got[1].LastBarAt == nil || !got[1].LastBarAt.Equal(wantLast) {
		t.Fatalf("5m last bar = %v, want %v", got[1].LastBarAt, wantLast)
	}
}

func TestCalculateLatestRSIWaitsForFifteenClosedBars(t *testing.T) {
	base := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	var points []at.LatestPricePoint
	for i := 0; i < 14; i++ {
		points = append(points, at.LatestPricePoint{
			Venue: "KRX", Session: "KRX_REGULAR", MarketTime: base.Add(time.Duration(i)*time.Minute - time.Second),
			Close: json.RawMessage([]byte("100")),
		})
	}
	result := latestPriceResult{Key: at.MinuteRequestKey{Market: "kr", Venue: "KRX", Session: "KRX_REGULAR"}, Result: &at.LatestMinutesResult{Bars: points}}
	got := calculateLatestRSI("kr", []latestPriceResult{result}, nil, base.Add(14*time.Minute))
	if len(got) != 2 || got[0].Count != 14 || got[0].Reason != "계산 대기" || got[0].Value != nil || got[1].Reason != "계산 대기" {
		t.Fatalf("insufficient latest RSI = %#v, want pending 14/15 and 2/15", got)
	}
}

func TestCalculateLatestRSIKeepsKRXAndNTXSessionsApart(t *testing.T) {
	base := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	var stored []MinuteBar
	var results []latestPriceResult
	for _, venue := range []string{"KRX", "NTX"} {
		session := "KRX_REGULAR"
		if venue == "NTX" {
			session = "NXT_OVERLAP"
		}
		for i := 0; i < 15; i++ {
			closeValue := float64(i + 1)
			if i%2 == 1 {
				closeValue = float64(i - 1)
			}
			if venue == "NTX" {
				closeValue = 100 - closeValue
			}
			stored = append(stored, MinuteBar{At: base.Add(time.Duration(i)*5*time.Minute + 4*time.Minute), Venue: venue, Session: session, Close: closeValue})
		}
		results = append(results, latestPriceResult{Key: at.MinuteRequestKey{Market: "kr", Venue: venue, Session: session}, Result: &at.LatestMinutesResult{}})
	}
	got := calculateLatestRSI("kr", results, stored, base.Add(80*time.Minute))
	if len(got) != 4 || got[0].Venue != "KRX" || got[1].Venue != "KRX" || got[2].Venue != "NTX" || got[3].Venue != "NTX" {
		t.Fatalf("venue/session RSI = %#v", got)
	}
	for i := range got {
		if got[i].Count != 15 || got[i].Value == nil {
			t.Fatalf("series mixed or incomplete: %#v", got[i])
		}
	}
	if math.Abs(*got[0].Value-*got[2].Value) < 1 || math.Abs(*got[1].Value-*got[3].Value) < 1 {
		t.Fatalf("KRX/NTX RSI values were mixed: %#v", got)
	}
}

func TestCalculateLatestRSINormalizesVenueAndStoredSessionAliases(t *testing.T) {
	base := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	var stored []MinuteBar
	var ntxPoints []at.LatestPricePoint
	for i := 0; i < 15; i++ {
		closeValue := float64(i + 1)
		if i%2 == 1 {
			closeValue = float64(i - 1)
		}
		atTime := base.Add(time.Duration(i) * 5 * time.Minute)
		ntxPoints = append(ntxPoints, at.LatestPricePoint{
			Venue: "NTX", Session: "NXT_OVERLAP", MarketTime: atTime,
			Close: json.RawMessage([]byte(fmt.Sprintf("%g", closeValue))),
		})
	}
	ntx := latestPriceResult{
		Key:    at.MinuteRequestKey{Market: "kr", Venue: "NXT", Session: "NXT_OVERLAP"},
		Result: &at.LatestMinutesResult{Key: at.MinuteRequestKey{Market: "kr", Venue: "NTX", Session: "NXT_OVERLAP"}, Bars: ntxPoints},
	}
	for i := 0; i < 75; i++ {
		closeValue := float64(i/5 + 1)
		if i/5%2 == 1 {
			closeValue = float64(i/5 - 1)
		}
		stored = append(stored, MinuteBar{
			At: base.Add(time.Duration(i) * time.Minute), Venue: "NASD", Session: "US_DAY", Close: closeValue,
		})
	}
	us := latestPriceResult{
		Key:    at.MinuteRequestKey{Market: "us", Venue: "NASD", Session: "US_REGULAR"},
		Result: &at.LatestMinutesResult{Key: at.MinuteRequestKey{Market: "us", Venue: "NASD", Session: "US_REGULAR"}},
	}
	gotKR := calculateLatestRSI("kr", []latestPriceResult{ntx}, nil, base.Add(80*time.Minute))
	if len(gotKR) != 2 || gotKR[0].Venue != "NTX" || gotKR[0].Count != 15 || gotKR[1].Count != 15 || gotKR[1].Value == nil {
		t.Fatalf("NXT/NTX normalized series = %#v", gotKR)
	}
	gotUS := calculateLatestRSI("us", []latestPriceResult{us}, stored, base.Add(75*time.Minute))
	if len(gotUS) != 2 || gotUS[0].Session != "US_REGULAR" || gotUS[0].Count != 75 || gotUS[1].Count != 15 || gotUS[1].Value == nil {
		t.Fatalf("US_DAY stored session was dropped: %#v", gotUS)
	}
}

func TestCalculateLatestRSIBoundsReturnedBarsToCalendarSession(t *testing.T) {
	base := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	start, end, now := base.Add(30*time.Minute), base.Add(time.Hour), base.Add(50*time.Minute)
	var points []at.LatestPricePoint
	for i := 0; i < 15; i++ {
		points = append(points, at.LatestPricePoint{
			Venue: "KRX", Session: "KRX_REGULAR", MarketTime: base.Add(time.Duration(i) * time.Minute),
			Close: json.RawMessage([]byte("100")),
		})
	}
	for i := 0; i < 14; i++ {
		points = append(points, at.LatestPricePoint{
			Venue: "KRX", Session: "KRX_REGULAR", MarketTime: start.Add(time.Duration(i) * time.Minute),
			Close: json.RawMessage([]byte("100")),
		})
	}
	result := latestPriceResult{
		Key: at.MinuteRequestKey{Market: "kr", Venue: "KRX", Session: "KRX_REGULAR"}, Start: start, End: end,
		Result: &at.LatestMinutesResult{Key: at.MinuteRequestKey{Market: "kr", Venue: "KRX", Session: "KRX_REGULAR"}, Bars: points},
	}
	got := calculateLatestRSI("kr", []latestPriceResult{result}, nil, now)
	if len(got) != 2 || got[0].Count != 14 || got[0].Reason != "계산 대기" {
		t.Fatalf("bars before the current session were included: %#v", got)
	}
}

func TestCalculateLiveRSIExcludesOpenBucket(t *testing.T) {
	base := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	bars := make([]MinuteBar, 0, 15)
	for i := 0; i < 14; i++ {
		bars = append(bars, MinuteBar{At: base.Add(time.Duration(i)*5*time.Minute + 4*time.Minute), Venue: "KRX", Close: float64(i + 1)})
	}
	bars = append(bars, MinuteBar{At: base.Add(14*5*time.Minute + time.Minute), Venue: "KRX", Close: 500})
	got := calculateLiveRSI("kr", bars, base.Add(14*5*time.Minute+2*time.Minute))
	if len(got) != 1 || got[0].Buckets != 14 || got[0].Value != nil || got[0].Reason != "계산 대기" {
		t.Fatalf("open bucket result = %#v, want 14 closed buckets and insufficient-data state", got)
	}
}

func TestCalculateLiveRSIKeepsKRVenuesSeparate(t *testing.T) {
	base := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	var bars []MinuteBar
	for i := 0; i < 15; i++ {
		krx, ntx := float64(i+1), float64(30-i)
		if i == 14 {
			krx = 13
			ntx = 18
		}
		at := base.Add(time.Duration(i)*5*time.Minute + 4*time.Minute)
		received := at.Add(3 * time.Minute)
		bars = append(bars,
			MinuteBar{At: at, ReceivedAt: received, Venue: "KRX", Close: krx},
			MinuteBar{At: at, ReceivedAt: received, Venue: "NTX", Close: ntx},
		)
	}
	got := calculateLiveRSI("kr", bars, base.Add(15*5*time.Minute))
	if len(got) != 2 || got[0].Venue != "KRX" || got[1].Venue != "NTX" {
		t.Fatalf("venues = %#v, want separate sorted KRX and NTX results", got)
	}
	if got[0].Value == nil || got[1].Value == nil || math.Abs(*got[0].Value-*got[1].Value) < 1 {
		t.Fatalf("venue RSI values = %#v, want independent values", got)
	}
	if got[0].Buckets != 15 || got[1].Buckets != 15 || got[0].Minutes != 15 || got[1].Minutes != 15 {
		t.Fatalf("venue counts = %#v", got)
	}
	wantLast := base.Add(14*5*time.Minute + 7*time.Minute)
	if !got[0].LastReceived.Equal(wantLast) || !got[1].LastReceived.Equal(wantLast) {
		t.Fatalf("last received times = %v, %v, want %v", got[0].LastReceived, got[1].LastReceived, wantLast)
	}
}

func TestCalculateLiveRSINoBarsHasReasonAndNoNumber(t *testing.T) {
	got := calculateLiveRSI("kr", nil, time.Now())
	if len(got) != 0 {
		t.Fatalf("no-bar results = %#v, want none", got)
	}
}

func TestCalculateLiveRSIUnsupportedVenueHasNoValue(t *testing.T) {
	at := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	got := calculateLiveRSI("kr", []MinuteBar{{At: at, ReceivedAt: at.Add(time.Second), Venue: "OTHER", Close: 1}}, at.Add(time.Minute))
	if len(got) != 1 || got[0].Reason != "미지원" || got[0].Value != nil || !got[0].LastReceived.Equal(at.Add(time.Second)) {
		t.Fatalf("unsupported venue result = %#v", got)
	}
	if supportedRSIVenue("binance", "BINANCE") {
		t.Fatal("crypto market should be unsupported for live RSI")
	}
}

func TestFormatRSITimeUsesPlaceholderUntilBucketCloses(t *testing.T) {
	if got := formatRSITime(nil); got != "-" {
		t.Fatalf("formatRSITime(nil) = %q, want placeholder", got)
	}
}

type emptyMinuteSource struct{}

func (emptyMinuteSource) ReadSessionMinutes(context.Context, string, string, time.Time) ([]MinuteBar, error) {
	return nil, nil
}

func TestLiveRSIStoredMinuteReadRecordsCollectionHit(t *testing.T) {
	usage := collectionusage.New()
	s := server{rsi: emptyMinuteSource{}, collectionUsage: usage}
	_, _, readErr := s.liveRSIData(context.Background(), "kr", "005930", time.Now())
	if readErr != "" {
		t.Fatalf("live RSI read error = %q", readErr)
	}
	if _, ok := usage.LastUsed("board", "research.kr_candles_1m"); !ok {
		t.Fatal("successful live RSI minute read did not record the table hit")
	}
}

func TestSymbolPageShowsNoBarsWithoutANumber(t *testing.T) {
	run := testRun("kr")
	run.Symbol = "005930"
	run.Boards["buy"] = []at.ScoringRow{{Symbol: run.Symbol}}
	handler, err := newHandlerWithRSI(&fixture{run: run}, nil, emptyMinuteSource{}, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, handler, "GET", "/symbol?market=kr&run="+runID+"&symbol=005930", false, 200)
	start := strings.Index(body, `id="live-rsi"`)
	if start < 0 {
		t.Fatalf("live RSI panel missing: %s", body)
	}
	panel := body[start:]
	panel = panel[:strings.Index(panel, "</section>")]
	if !strings.Contains(panel, "오늘 분봉 없음") || strings.Contains(panel, "0.00") || strings.Contains(panel, "NaN") {
		t.Fatalf("empty session panel = %s", panel)
	}
}

func TestLiveRSIPollDoesNotRestartOnFragmentSwap(t *testing.T) {
	source, err := files.ReadFile("symbol.html")
	if err != nil {
		t.Fatal(err)
	}
	body := string(source)
	if !strings.Contains(body, `hx-trigger="every 5s"`) || strings.Contains(body, `hx-trigger="load, every 5s"`) {
		t.Fatalf("poll trigger restarts on fragment replacement: %s", body)
	}
}

func TestLastReceivedDoesNotFallBackToMarketBarTime(t *testing.T) {
	barAt := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	if got := formatRSILastReceived(time.Time{}, &barAt); got != "-" {
		t.Fatalf("receive time fell back to market time: %q", got)
	}
}
