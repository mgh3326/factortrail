package board

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/kistape"
)

// The fixed samples of hk 8569 are fixtures, never live reads.

// closeHeading matches a table or card heading that calls its column a close.
var closeHeading = regexp.MustCompile(`<(th|dt|h[1-6])[^>]*>[^<]*종가[^<]*</(th|dt|h[1-6])>`)

// basisMoversPage renders /movers for one symbol with one minute bar.
func basisMoversPage(t *testing.T, symbol string, bar MoverBar, prev PrevClose, now time.Time, opts ...Option) string {
	t.Helper()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	data := MoverData{
		Date:      now.In(kst).Format(time.DateOnly),
		Captures:  []MoverCapture{{Symbol: symbol, CapturedAt: bar.At}},
		Bars:      map[string][]MoverBar{symbol: {bar}},
		PrevClose: map[string]PrevClose{symbol: prev},
	}
	run := testRun("kr")
	f := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	h, err := NewWithDataUseReader(f, nil, append([]Option{WithMovers(moverFake{data: data}), withTestLatest(run)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return html.UnescapeString(request(t, h, http.MethodGet, "/movers?market=kr", false, http.StatusOK))
}

func krBar(venue string, at time.Time, price float64) MoverBar {
	return MoverBar{At: at, ReceivedAt: at.Add(time.Minute), Venue: venue, Open: price, Close: price}
}

// requireTwice checks a label on both the table and the card of a mover row.
func requireTwice(t *testing.T, body, text string) {
	t.Helper()
	if got := strings.Count(body, text); got != 2 {
		t.Errorf("%q appears %d times, want 2 (table and card)", text, got)
	}
}

func TestPriceBasisSamsungOfficialCloseMarksDifferingStoredDaily(t *testing.T) {
	stored := 190900.0
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, kst)
	body := basisMoversPage(t, "005930", krBar("KRX", now.Add(-time.Minute), 189500),
		PrevClose{Close: 188800, Date: "2026-12-04", Source: "krx_official_daily", StoredDaily: &stored}, now)

	requireTwice(t, body, "기준 2026-12-04 KRX 정규장 종가 188,800 · 출처 krx_official_daily")
	requireTwice(t, body, `<small class="basis-diff">불일치: 2026-12-04 저장 일봉 값(KRX 공식 미확인) 190,900 · 출처 kr_candles_1d · 공식 대비 +2,100</small>`)
	// The change is measured from the official close, not the stored value.
	requireText(t, body, "+0.37%")
	rejectText(t, body, "종가 190,900")
}

func TestPriceBasisStoredDailyAloneIsNeverCalledAClose(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, kst)
	body := basisMoversPage(t, "005930", krBar("KRX", now.Add(-time.Minute), 189500),
		PrevClose{Close: 190900, Date: "2026-12-04", Source: "kr_candles_1d"}, now)

	requireTwice(t, body, "기준 2026-12-04 저장 일봉 값(KRX 공식 미확인) 190,900 · 출처 kr_candles_1d")
	rejectText(t, body, "종가 190,900", "불일치")
	if got := closeHeading.FindString(body); got != "" {
		t.Errorf("stored daily value sits under a close heading: %s", got)
	}
}

func TestPriceBasisHyosungOfficialClose(t *testing.T) {
	stored := 205000.0
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, kst)
	body := basisMoversPage(t, "000650", krBar("KRX", now.Add(-time.Minute), 206000),
		PrevClose{Close: 205000, Date: "2026-12-04", Source: "krx_official_daily", StoredDaily: &stored}, now)

	requireTwice(t, body, "기준 2026-12-04 KRX 정규장 종가 205,000 · 출처 krx_official_daily")
	rejectText(t, body, "불일치", "basis-diff")
}

func TestPriceBasisMoverMinutePricesCarryTheirSession(t *testing.T) {
	for _, tc := range []struct {
		name, venue, session string
		at                   time.Time
	}{
		{"nxt after", "NTX", "NXT 애프터", time.Date(2026, 12, 4, 19, 59, 0, 0, kst)},
		{"nxt pre", "NTX", "NXT 프리", time.Date(2026, 12, 4, 8, 30, 0, 0, kst)},
		{"nxt during krx hours", "NTX", "장중(NXT)", time.Date(2026, 12, 4, 10, 0, 0, 0, kst)},
		{"krx intraday", "KRX", "장중(KRX 정규장)", time.Date(2026, 12, 4, 10, 0, 0, 0, kst)},
		{"krx closing minute", "KRX", "장중(KRX 정규장)", time.Date(2026, 12, 4, 15, 30, 0, 0, kst)},
		{"krx after", "KRX", "KRX 애프터", time.Date(2026, 12, 4, 16, 30, 0, 0, kst)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := basisMoversPage(t, "005930", krBar(tc.venue, tc.at, 190900),
				PrevClose{Close: 187000, Date: "2026-12-03", Source: "krx_official_daily"}, tc.at.Add(time.Minute))

			requireTwice(t, body, "<small>2026-12-04 · "+tc.venue+" · "+tc.session+" · 출처 kr_candles_1m · 봉 최초 수신 "+hms(tc.at.Add(time.Minute))+"</small>")
			requireText(t, body, tc.at.Format("15:04")+" 190,900")
			rejectText(t, body, "종가 190,900")
			if got := closeHeading.FindString(body); got != "" {
				t.Errorf("minute price sits under a close heading: %s", got)
			}
		})
	}
}

func TestPublicMinuteShapeKeepsLegacyBoardPayloadGolden(t *testing.T) {
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, kst)
	legacy := struct {
		TimeUTC        time.Time
		Venue, Session string
		Open, Close    float64
		ReceivedAt     time.Time
	}{at, "KRX", "KRX_REGULAR", 189500, 189500, at.Add(time.Minute)}
	public := struct {
		Time           time.Time
		Venue, Session string
		Open, Close    float64
		ReceivedAt     time.Time
	}{at, "KRX", "KRX_REGULAR", 189500, 189500, at.Add(time.Minute)}
	legacyBar := MoverBar{At: legacy.TimeUTC, Venue: legacy.Venue, Segment: legacy.Session, Open: legacy.Open, Close: legacy.Close, ReceivedAt: legacy.ReceivedAt}
	publicBar := MoverBar{At: public.Time, Venue: public.Venue, Segment: public.Session, Open: public.Open, Close: public.Close, ReceivedAt: public.ReceivedAt}
	want := basisMoversPage(t, "005930", legacyBar, PrevClose{Close: 187000, Date: "2026-12-03", Source: "krx_official_daily"}, at.Add(time.Minute))
	got := basisMoversPage(t, "005930", publicBar, PrevClose{Close: 187000, Date: "2026-12-03", Source: "krx_official_daily"}, at.Add(time.Minute))
	if got != want {
		t.Fatalf("public-shape board payload differs from the legacy fixture:\n--- legacy ---\n%s\n--- public ---\n%s", want, got)
	}
	requireText(t, got, "10:00 189,500")
}

func TestPriceBasisFillwireTradeIsLabelledIntraday(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 30, 0, kst)
	trade := kistape.Quote{
		Kind: kistape.KindTrade, Market: "kr", Venue: kistape.VenueKRX, Session: "mock",
		Freshness: kistape.FreshnessFresh, TradePrice: 190900,
		ProviderTime: kistape.ProviderTime{Time: now.Add(-10 * time.Second)},
	}
	body := basisMoversPage(t, "005930", krBar("KRX", now.Add(-90*time.Second), 190800),
		PrevClose{Close: 187000, Date: "2026-12-03", Source: "krx_official_daily"}, now,
		WithMoverTrades(moverTradesFake{"005930": trade}))

	requireText(t, body, "Fillwire 체결 190,900원")
	requireTwice(t, body, "10:00:20</time> · 2026-12-04 · 장중(KRX 정규장) · 출처 Fillwire")
	rejectText(t, body, "종가 190,900")
}

// basisSymbolPrices renders the symbol detail's latest quote and bar, as AT
// returns them for one venue and session.
func basisSymbolPrices(t *testing.T, market, symbol, venue, session, source, price string, marketTime time.Time) string {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stamp := marketTime.UTC().Format(time.RFC3339)
		fmt.Fprintf(w, `{"key":{"market":%q,"symbol":%q,"venue":%q,"session":%q},"read_at":%q,"quote":{"status":"ok","source":%q,"market_time":%q,"first_received_at":%q,"price":%q},"minute_read":{"status":"ok","state":"complete","bars":[{"source":%q,"market_time":%q,"first_received_at":%q,"close":%q}]},"provider_calls":1}`,
			market, symbol, venue, session, stamp, source, stamp, stamp, price, source, stamp, stamp, price)
	}))
	t.Cleanup(upstream.Close)
	client, err := at.NewMinuteRequests(upstream.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	sessions := fixedMinuteSessions{{Venue: venue, Session: session, Start: marketTime.Add(-time.Hour), End: marketTime.Add(time.Hour)}}
	handler, err := New(&fixture{run: testRun(market)}, WithPriceMinutes(client, sessions, nil))
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/symbol/prices?market="+market+"&symbol="+symbol, nil)
	r.Header.Set("Origin", "http://"+r.Host)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("symbol prices = %d: %s", w.Code, w.Body.String())
	}
	return html.UnescapeString(w.Body.String())
}

func TestPriceBasisSymbolQuoteAndBarsAreNeverAClose(t *testing.T) {
	for _, tc := range []struct {
		name, market, symbol, venue, session, price, shown, label string
		at                                                        time.Time
	}{
		{"nxt after", "kr", "005930", "NTX", "NXT_POST", "190900", "190,900", "거래일 2026-12-04 · NXT 애프터", time.Date(2026, 12, 4, 19, 59, 0, 0, kst)},
		{"krx intraday", "kr", "005930", "KRX", "KRX_REGULAR", "189500", "189,500", "거래일 2026-12-04 · 장중(KRX 정규장)", time.Date(2026, 12, 4, 10, 0, 0, 0, kst)},
		// 13:00 ET is already 2026-12-05 in KST; the trading day stays 12-04.
		{"us intraday", "us", "LNG", "NYSE", "US_REGULAR", "324.61", "324.61", "거래일 2026-12-04 · 장중(미국 정규장)", time.Date(2026, 12, 4, 13, 0, 0, 0, etLoc)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := basisSymbolPrices(t, tc.market, tc.symbol, tc.venue, tc.session, "KIS", tc.price, tc.at)
			// One quote line and one minute bar line.
			line := tc.shown + " · " + tc.label + " · " + tc.venue + " · " + tc.session + " · KIS"
			if got := strings.Count(body, line); got != 2 {
				t.Errorf("%q appears %d times, want 2 (quote and bar):\n%s", line, got, body)
			}
			rejectText(t, body, "종가")
		})
	}
}

func TestPriceBasisUSRegularClose(t *testing.T) {
	// The board has no US daily-close screen; the shared label is what one
	// would render (design answer to ESC fthk8569-price-basis-decision-1).
	got := dailyPriceText("us", "2026-12-04", "324.61", "us_candles_1d")
	if want := "2026-12-04 미국 정규장 종가 $324.61 · 출처 us_candles_1d"; got != want {
		t.Errorf("US regular close = %q, want %q", got, want)
	}
}

func TestPriceBasisRetrospectiveMinuteBar(t *testing.T) {
	segment := at.BarRowSessionSegment("NXT_POST")
	view := storedBar("kr", at.BarRow{Time: time.Date(2026, 12, 4, 19, 59, 0, 0, kst), SessionSegment: &segment})
	if got, want := view.Basis(), "거래일 2026-12-04 · NXT 애프터"; got != want {
		t.Errorf("stored bar basis = %q, want %q", got, want)
	}
	// The US day market opens at 20:00 ET and belongs to the next day.
	day := at.BarRowSessionSegment("US_DAY")
	view = storedBar("us", at.BarRow{Time: time.Date(2026, 12, 3, 21, 0, 0, 0, etLoc), SessionSegment: &day})
	if got, want := view.Basis(), "거래일 2026-12-04 · 미국 데이"; got != want {
		t.Errorf("day market basis = %q, want %q", got, want)
	}
	view = storedBar("kr", at.BarRow{Time: time.Date(2026, 12, 4, 19, 59, 0, 0, kst)})
	if got, want := view.Basis(), "거래일 2026-12-04 · 세션 미확인"; got != want {
		t.Errorf("bar without a session = %q, want %q", got, want)
	}
}

func TestPriceBasisOrderPreviewQuote(t *testing.T) {
	page := newOrderPreviewPage(at.OrderPreview{
		Plan:  at.PlanSummary{Market: "kr_nxt"},
		Quote: &at.StoredQuote{Price: "190900", Venue: "NXT", Source: "KIS", BarStart: "2026-12-04T19:59:00+09:00"},
	})
	requireText(t, page.Quote, "190,900 · 거래일 2026-12-04 · NXT 애프터 · NXT · KIS")
	rejectText(t, page.Quote, "종가")
}

func TestPriceBasisSwingStoredDailyIsNeverCalledAClose(t *testing.T) {
	row := swingRowFor(at.KRSwingSignal{SessionDate: "2026-12-04", Close: "190900", CaptureSource: "kr_candles_1d"})
	requireText(t, row.Conditions[0], "2026-12-04 저장 일봉 값(KRX 공식 미확인) 190900 · 출처 kr_candles_1d")
	rejectText(t, row.Conditions[0], "종가")
}
