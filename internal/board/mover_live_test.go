package board

import (
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/kistape"
)

type moverTradesFake map[string]kistape.Quote

func (f moverTradesFake) Quote(symbol string) (kistape.Quote, bool) {
	quote, ok := f[symbol]
	return quote, ok
}

func TestMoversRefreshShowsFreshFillwireTradeWithoutChangingStoredBar(t *testing.T) {
	data, now := moversFixture()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("kr")
	scoring := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	fresh := kistape.Quote{
		Kind: kistape.KindTrade, Market: "kr", Venue: kistape.VenueKRX, Session: "mock",
		Freshness: kistape.FreshnessFresh, TradePrice: 523000,
		ProviderTime: kistape.ProviderTime{Time: now.Add(-10 * time.Second)},
	}
	stale := fresh
	stale.TradePrice = 99999
	stale.ProviderTime.Time = now.Add(-2 * time.Minute)
	trades := moverTradesFake{"267260": fresh, "034020": stale}
	h, err := NewWithDataUseReader(scoring, nil, WithMovers(moverFake{data: data}), WithMoverTrades(trades), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/movers", false, 200)
	requireText(t, body, `hx-get="/movers"`, "Fillwire 체결 523000원 · KIS 모의 접속", "09:30:20", "09:29 521000")
	rejectText(t, body, "99999", "<h1>후보 점수표</h1>")
	requireText(t, request(t, h, "GET", "/", false, 200), "Fillwire 체결 523000원")
	rejectText(t, request(t, h, "GET", "/?market=kr&run="+run.ID, false, 200), "Fillwire 체결", `hx-get="/movers"`)
	rejectText(t, request(t, h, "GET", "/?market=us", false, 200), "Fillwire 체결", `hx-get="/movers"`)
}

func TestMoversRefreshIsUnavailableWithoutTradeSource(t *testing.T) {
	run := testRun("kr")
	scoring := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	h, err := NewWithDataUseReader(scoring, nil, WithMovers(moverFake{}), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	request(t, h, "GET", "/movers", false, 404)
}
