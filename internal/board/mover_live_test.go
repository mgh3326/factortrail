package board

import (
	"context"
	"errors"
	"strings"
	"sync"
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
	requireText(t, body, `hx-get="/movers?market=kr"`, "Fillwire 체결 523,000원 · KIS 모의 접속", "09:30:20", "09:29 521,000", "<h1>오늘 움직임</h1>")
	rejectText(t, body, "99999", "<h1>후보 점수표</h1>")
	fragment := request(t, h, "GET", "/movers?market=kr", true, 200)
	requireText(t, fragment, `id="movers"`, "Fillwire 체결 523,000원")
	rejectText(t, fragment, "<h1>오늘 움직임</h1>")
	rejectText(t, request(t, h, "GET", "/", false, 200), "Fillwire 체결", `hx-get="/movers`, `id="movers"`)
	rejectText(t, request(t, h, "GET", "/?market=kr&run="+run.ID, false, 200), "Fillwire 체결", `hx-get="/movers`, `id="movers"`)
	rejectText(t, request(t, h, "GET", "/?market=us", false, 200), "Fillwire 체결", `hx-get="/movers`, `id="movers"`)
}

func TestMoversPageRendersWithoutTradeSource(t *testing.T) {
	run := testRun("kr")
	scoring := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	h, err := NewWithDataUseReader(scoring, nil, WithMovers(moverFake{}), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/movers", false, 200)
	requireText(t, body, "<h1>오늘 움직임</h1>")
	rejectText(t, body, "Fillwire 체결")
}

// moverGate is a MoverSource with a controllable delay and a call count.
type moverGate struct {
	mu    sync.Mutex
	calls int
	data  MoverData
	err   error
	block chan struct{}
}

func (f *moverGate) ReadMovers(ctx context.Context, _ time.Time) (MoverData, error) {
	f.mu.Lock()
	f.calls++
	block, data, err := f.block, f.data, f.err
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return MoverData{}, ctx.Err()
		}
	}
	return data, err
}

func (f *moverGate) set(data MoverData, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data, f.err = data, err
}

func (f *moverGate) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// A slow refresh must not block concurrent renders: they keep serving the
// previous snapshot while one fetch runs.
func TestMoverSnapshotServesPreviousDuringSlowRead(t *testing.T) {
	data, now := moversFixture()
	later := now.Add(moverSnapshotTTL + time.Second)
	next := data
	next.Date = "2026-12-04"
	src := &moverGate{data: data}
	snap := &moverSnapshot{}
	ctx := context.Background()
	if _, err := snap.read(ctx, src, now); err != nil {
		t.Fatal(err)
	}
	src.set(next, nil)
	src.mu.Lock()
	src.block = make(chan struct{})
	src.mu.Unlock()
	fetched := make(chan MoverData, 1)
	go func() {
		data, err := snap.read(ctx, src, later)
		if err != nil {
			t.Error(err)
			return
		}
		fetched <- data
	}()
	// Give the fetcher a moment to enter the remote read.
	deadline := time.Now().Add(5 * time.Second)
	for src.count() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	got, err := snap.read(ctx, src, later)
	if err != nil {
		t.Fatal(err)
	}
	if got.Date != data.Date {
		t.Fatalf("concurrent read served %q during the slow refresh, want previous %q", got.Date, data.Date)
	}
	if n := src.count(); n != 2 {
		t.Fatalf("concurrent read started its own refresh: %d source calls", n)
	}
	src.mu.Lock()
	close(src.block)
	src.block = nil
	src.mu.Unlock()
	select {
	case got := <-fetched:
		if got.Date != next.Date {
			t.Fatalf("refresh published %q, want %q", got.Date, next.Date)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("slow refresh never published")
	}
}

// A failed read without a previous snapshot replays briefly, then retries on
// the next poll instead of sticking for the full TTL.
func TestMoverSnapshotRetriesFailedRead(t *testing.T) {
	_, now := moversFixture()
	src := &moverGate{err: errors.New("boom")}
	snap := &moverSnapshot{}
	ctx := context.Background()
	if _, err := snap.read(ctx, src, now); err == nil {
		t.Fatal("first read must report the failure")
	}
	if _, err := snap.read(ctx, src, now.Add(time.Second)); err == nil {
		t.Fatalf("failure must replay within the negative TTL")
	}
	if n := src.count(); n != 1 {
		t.Fatalf("negative TTL did not hold: %d source calls", n)
	}
	data, _ := moversFixture()
	src.set(data, nil)
	got, err := snap.read(ctx, src, now.Add(moverFailureTTL+time.Second))
	if err != nil || got.Date != data.Date {
		t.Fatalf("next poll must retry: data %q, err %v", got.Date, err)
	}
	if n := src.count(); n != 2 {
		t.Fatalf("retry did not read again: %d source calls", n)
	}
}

// A failed refresh keeps serving the last good snapshot and retries next.
func TestMoverSnapshotKeepsLastGoodOnFailure(t *testing.T) {
	data, now := moversFixture()
	later := now.Add(moverSnapshotTTL + time.Second)
	src := &moverGate{data: data}
	snap := &moverSnapshot{}
	ctx := context.Background()
	if _, err := snap.read(ctx, src, now); err != nil {
		t.Fatal(err)
	}
	src.set(MoverData{}, errors.New("boom"))
	got, err := snap.read(ctx, src, later)
	if err != nil || got.Date != data.Date || !got.ReadFailed {
		t.Fatalf("failed refresh must serve last good: data %q, err %v", got.Date, err)
	}
	src.set(data, nil)
	if _, err := snap.read(ctx, src, later.Add(moverFailureTTL+time.Second)); err != nil {
		t.Fatal(err)
	}
	if n := src.count(); n != 3 {
		t.Fatalf("next poll must retry: %d source calls", n)
	}
}

// Minutes OK but the Toss investor ranking times out: the snapshot keeps the
// last good ranking with its basis time and labels it 갱신 실패.
func TestMoverSnapshotPartialFailureKeepsLastGood(t *testing.T) {
	data, now := moversFixture()
	data.Listed = append(data.Listed, ListedSymbol{Symbol: "005930", Name: "삼성전자", Source: "토스 섹터 상승 순위"})
	later := now.Add(moverSnapshotTTL + time.Second)
	src := &moverGate{data: data}
	snap := &moverSnapshot{}
	ctx := context.Background()
	if _, err := snap.read(ctx, src, now); err != nil {
		t.Fatal(err)
	}
	next, _ := moversFixture()
	next.Listed = []ListedSymbol{{Symbol: "005930", Name: "삼성전자", Source: "토스 섹터 상승 순위"}}
	next.Gaps = map[string]string{"토스 투자자 순위": "읽을 수 없음"}
	src.set(next, nil)
	got, err := snap.read(ctx, src, later)
	if err != nil {
		t.Fatal(err)
	}
	kept := false
	for _, l := range got.Listed {
		if l.Symbol == "012330" && l.Source == "토스 투자자 순위" {
			kept = true
		}
	}
	if !kept {
		t.Fatalf("partial refresh dropped the last good ranking: %+v", got.Listed)
	}
	if got.Stale["토스 투자자 순위"] != now {
		t.Fatalf("stale basis = %v, want the previous fetch %v", got.Stale["토스 투자자 순위"], now)
	}
	nowFunc = func() time.Time { return later }
	t.Cleanup(func() { nowFunc = time.Now })
	section := buildMovers(got, later)
	want := "토스 투자자 순위 갱신 실패 (마지막 성공 " + hms(now) + ") · 읽을 수 없음"
	found := false
	for _, gap := range section.Gap {
		if gap == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("gaps = %q, want %q", section.Gap, want)
	}
	row := rowOf(t, section, "012330")
	if row.ListedSource != "토스 투자자 순위" {
		t.Fatalf("kept row lost its source: %+v", row)
	}
}

// A ranking failure with no previous success keeps nothing and reads 미수집.
func TestMoverSnapshotFirstReadFailureShowsMissing(t *testing.T) {
	data, now := moversFixture()
	data.Listed = nil
	data.Gaps = map[string]string{"토스 투자자 순위": "읽을 수 없음"}
	src := &moverGate{data: data}
	snap := &moverSnapshot{}
	got, err := snap.read(context.Background(), src, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Listed) != 0 || len(got.Stale) != 0 {
		t.Fatalf("first read must keep nothing: %+v", got)
	}
	section := buildMovers(got, now)
	want := "토스 투자자 순위 미수집 · 읽을 수 없음"
	for _, gap := range section.Gap {
		if gap == want {
			return
		}
	}
	t.Fatalf("gaps = %q, want %q", section.Gap, want)
}

// The header shows the screen cadence together with the newest stored minute
// and the newest Fillwire trade behind the rows.
func TestMoversSectionShowsStoredMinuteAndTradeTimes(t *testing.T) {
	data, now := moversFixture()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("kr")
	scoring := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	trades := moverTradesFake{"267260": kistape.Quote{
		Kind: kistape.KindTrade, Market: "kr", Venue: kistape.VenueKRX, Session: "mock",
		Freshness: kistape.FreshnessFresh, TradePrice: 523000,
		ProviderTime: kistape.ProviderTime{Time: now.Add(-10 * time.Second)},
	}}
	h, err := NewWithDataUseReader(scoring, nil, WithMovers(moverFake{data: data}), WithMoverTrades(trades), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/movers", false, 200)
	requireText(t, body, "15초마다 확인합니다", "저장 분봉 09:29:00", "Fillwire 체결 09:30:20")
}

// Three reads — good, fail, fail — still show the kept ranking with the
// first failure's basis: an outage past one snapshot cycle must not empty
// the panel into 미수집.
func TestMoverSnapshotPartialFailureAcrossRepeatedFailures(t *testing.T) {
	data, now := moversFixture()
	later := now.Add(moverSnapshotTTL + time.Second)
	third := later.Add(moverSnapshotTTL + time.Second)
	src := &moverGate{data: data}
	snap := &moverSnapshot{}
	ctx := context.Background()
	if _, err := snap.read(ctx, src, now); err != nil {
		t.Fatal(err)
	}
	fail := func() MoverData {
		next, _ := moversFixture()
		next.Listed = nil
		next.Gaps = map[string]string{"토스 투자자 순위": "읽을 수 없음"}
		return next
	}
	src.set(fail(), nil)
	if _, err := snap.read(ctx, src, later); err != nil {
		t.Fatal(err)
	}
	src.set(fail(), nil)
	got, err := snap.read(ctx, src, third)
	if err != nil {
		t.Fatal(err)
	}
	kept := false
	for _, l := range got.Listed {
		if l.Symbol == "012330" && l.Source == "토스 투자자 순위" {
			kept = true
		}
	}
	if !kept {
		t.Fatalf("repeated failure dropped the last good ranking: %+v", got.Listed)
	}
	if got.Stale["토스 투자자 순위"] != now {
		t.Fatalf("stale basis = %v, want the first fetch %v, not the failed one", got.Stale["토스 투자자 순위"], now)
	}
	section := buildMovers(got, third)
	want := "토스 투자자 순위 갱신 실패 (마지막 성공 " + hms(now) + ") · 읽을 수 없음"
	for _, gap := range section.Gap {
		if gap == want {
			return
		}
	}
	t.Fatalf("gaps = %q, want %q", section.Gap, want)
}

// Outside the KRX regular session the board renders the last snapshot once:
// no hx-trigger polling and no snapshot refresh on repeat loads.
func TestMoversNoRefreshOutsideSession(t *testing.T) {
	data, _ := moversFixture()
	outside := time.Date(2026, 12, 6, 10, 0, 0, 0, kst) // Sunday: 미확인
	nowFunc = func() time.Time { return outside }
	t.Cleanup(func() { nowFunc = time.Now })
	src := &moverGate{data: data}
	run := testRun("kr")
	scoring := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	h, err := NewWithDataUseReader(scoring, nil, WithMovers(src), WithMoverTrades(moverTradesFake{}), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	rejectText(t, request(t, h, "GET", "/", false, 200), `id="movers"`, "저장된 자료로만 표시합니다")
	body := request(t, h, "GET", "/movers?market=kr", false, 200)
	requireText(t, body, "저장된 자료로만 표시합니다(페이지를 열 때 읽음)")
	rejectText(t, body, "every 15s", `hx-get="/movers`)
	rejectText(t, request(t, h, "GET", "/movers?market=kr", true, 200), "every 15s")
	if n := src.count(); n != 1 {
		t.Fatalf("outside the session two movers loads and one fragment must render one read, got %d", n)
	}
}

func TestMovers425420RefreshAndBarOrdering(t *testing.T) {
	atKST := func(h, m, s int) time.Time { return time.Date(2026, 12, 9, h, m, s, 0, kst) }
	now := atKST(14, 17, 25)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	krx := MoverBar{At: atKST(14, 16, 0), ReceivedAt: atKST(14, 17, 20), Venue: "KRX", Segment: "KRX_REGULAR", Close: 54600}
	overlap := MoverBar{At: krx.At, ReceivedAt: krx.ReceivedAt, Venue: "NTX", Segment: "NXT_OVERLAP", Close: 54500}
	next := MoverBar{At: atKST(16, 41, 0), ReceivedAt: atKST(16, 42, 11), Venue: "NTX", Segment: "NXT_POST", Close: 54600}
	late := overlap
	late.ReceivedAt = atKST(16, 42, 12) // Simulate an older minute delivered after the latest.
	data := MoverData{
		Date:      "2026-12-09",
		Captures:  []MoverCapture{{Symbol: "425420", Name: "티에프이", CapturedAt: atKST(13, 21, 26)}},
		Bars:      map[string][]MoverBar{"425420": {overlap}},
		PrevClose: map[string]PrevClose{"425420": {Close: 50600, Date: "2026-12-08", Source: sourceKRXOfficialDaily}},
	}
	src := &moverGate{data: data}
	run := testRun("kr")
	h, err := NewWithDataUseReader(&fixture{run: run}, nil, WithMovers(src), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	const route = "/movers?market=kr"
	initial := request(t, h, "GET", route, false, 200)
	if !strings.Contains(initial, "14:16 54,500") || !strings.Contains(initial, "<td>NTX<small>장중(NXT)</small>") {
		t.Error("14:16 NTX price did not carry its own session label")
	}
	afterKRX := next
	afterKRX.Venue, afterKRX.Segment = "KRX", "KRX_AFTER"
	boundary := MoverBar{At: atKST(15, 30, 0), ReceivedAt: atKST(15, 31, 51), Venue: "KRX", Segment: "UNKNOWN", Close: 54200}
	open := MoverBar{At: atKST(9, 0, 0), Venue: "KRX", Segment: "KRX_REGULAR", Open: 50000, Close: 50000}
	five := MoverBar{At: atKST(15, 25, 0), Venue: "KRX", Segment: "KRX_REGULAR", Close: 54000}
	fifteen := MoverBar{At: atKST(15, 15, 0), Venue: "KRX", Segment: "KRX_REGULAR", Close: 53500}
	data.Bars = map[string][]MoverBar{"425420": {krx, open, five, fifteen, boundary}}
	src.set(data, nil)
	now = atKST(15, 32, 0)
	betweenSessions := request(t, h, "GET", route, true, 200)
	requireText(t, betweenSessions, "15:30 54,200", "<td>KRX<small>세션 미확인</small>")
	requireText(t, betweenSessions, `hx-get="/movers?market=kr"`, `hx-trigger="every 15s"`, "&#43;8.40%", "&#43;0.37%", "&#43;1.31%")
	rejectText(t, betweenSessions, "<h1>오늘 움직임</h1>")

	data.Bars = map[string][]MoverBar{"425420": {afterKRX, next, krx, late}}
	src.set(data, nil)
	now = atKST(16, 42, 15)
	reopened := request(t, h, "GET", route, true, 200)
	requireText(t, reopened, "16:41 54,600", "현재 시장 NXT 애프터", "<td>NTX<small>NXT 애프터</small>", "봉 최초 수신 16:42:11", "16:42:15", "50,600", `hx-get="/movers?market=kr"`)
	rejectText(t, reopened, "14:16 54,500")
	if src.count() != 3 {
		t.Fatalf("expected three stored reads, got %d", src.count())
	}
}
