package board

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// countingSource counts candidate reads. The board serves requests while a
// background refresh runs, so the counters are mutex-guarded for -race.
type countingSource struct {
	*fixture
	mu                               sync.Mutex
	runCalls, runsCalls, latestCalls int
}

func (c *countingSource) Run(ctx context.Context, market, id string) (at.ScoringRun, error) {
	c.mu.Lock()
	c.runCalls++
	c.mu.Unlock()
	return c.fixture.Run(ctx, market, id)
}

func (c *countingSource) Runs(ctx context.Context, market string) ([]at.ScoringRunSummary, error) {
	c.mu.Lock()
	c.runsCalls++
	c.mu.Unlock()
	return c.fixture.Runs(ctx, market)
}

func (c *countingSource) LatestRun(ctx context.Context, market string) ([]at.ScoringRunSummary, error) {
	c.mu.Lock()
	c.latestCalls++
	c.mu.Unlock()
	return c.fixture.LatestRun(ctx, market)
}

func (c *countingSource) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runCalls + c.runsCalls + c.latestCalls
}

type countingMovers struct {
	data  MoverData
	err   error
	mu    sync.Mutex
	calls int
}

func (m *countingMovers) ReadMovers(context.Context, time.Time) (MoverData, error) {
	m.mu.Lock()
	m.calls++
	m.mu.Unlock()
	return m.data, m.err
}

func (m *countingMovers) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func tabsHandler(t *testing.T, source *fixture, movers *countingMovers) (http.Handler, *countingSource) {
	t.Helper()
	cs := &countingSource{fixture: source}
	h, err := NewWithDataUseReader(cs, nil, WithMovers(movers), withTestLatest(source.run))
	if err != nil {
		t.Fatal(err)
	}
	return h, cs
}

func TestTabsKeepRunAcrossScreens(t *testing.T) {
	data, now := moversFixture()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("kr")
	h, err := NewWithDataUseReader(&fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}, nil, WithMovers(moverFake{data: data}), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	board := request(t, h, "GET", "/?market=kr&run="+runID, false, 200)
	requireText(t, board, "<h1>후보 점수표</h1>", "/movers?market=kr&amp;run="+runID, `<option value="`+runID+`" selected>`)
	direct := request(t, h, "GET", "/?market=kr&run="+runID, false, 200)
	requireText(t, direct, `<option value="`+runID+`" selected>`, "후보 컷오프")
	movers := request(t, h, "GET", "/movers?market=kr&run="+runID, false, 200)
	requireText(t, movers, "<h1>오늘 움직임</h1>", "/?board=buy&amp;market=kr&amp;run="+runID)
	if !strings.Contains(movers, `aria-current="page">오늘 움직임`) {
		t.Error("movers page should mark 오늘 움직임 current")
	}
	if !strings.Contains(board, `aria-current="page">후보 점수표`) {
		t.Error("board page should mark 후보 점수표 current")
	}
}

func TestCandidateScreenPerformsZeroMoversReads(t *testing.T) {
	data, now := moversFixture()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("kr")
	movers := &countingMovers{data: data}
	h, _ := tabsHandler(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}, movers)
	for _, target := range []string{"/?market=kr", "/?market=kr&run=" + runID, "/?market=kr&run=" + runID + "&board=sell"} {
		body := request(t, h, "GET", target, false, 200)
		rejectText(t, body, `id="movers"`, "every 15s")
	}
	if n := movers.count(); n != 0 {
		t.Fatalf("candidate screen performed %d movers reads, want 0", n)
	}
}

func TestMoversScreenPerformsZeroCandidateReads(t *testing.T) {
	data, now := moversFixture()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("kr")
	movers := &countingMovers{data: data}
	h, cs := tabsHandler(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}, movers)
	before := movers.count()
	for _, target := range []string{"/movers?market=kr", "/movers?market=kr&run=" + runID, "/movers"} {
		body := request(t, h, "GET", target, false, 200)
		requireText(t, body, "오늘 움직임")
		rejectText(t, body, "<h1>후보 점수표</h1>")
	}
	if cs.total() != 0 {
		t.Fatalf("movers screen performed %d candidate reads, want 0", cs.total())
	}
	if movers.count() == before {
		t.Fatal("movers screen should read movers at least once")
	}
	fragment := request(t, h, "GET", "/movers?market=kr", true, 200)
	requireText(t, fragment, `id="movers"`)
	rejectText(t, fragment, "<h1>오늘 움직임</h1>")
	if cs.total() != 0 {
		t.Fatalf("movers fragment performed %d candidate reads, want 0", cs.total())
	}
}

func TestMoversRendersWhileCandidateSourceFails(t *testing.T) {
	data, now := moversFixture()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("kr")
	bad := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}, err: errors.New("scoring down")}
	cs := &countingSource{fixture: bad}
	h, err := NewWithDataUseReader(cs, nil, WithMovers(moverFake{data: data}))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/movers?market=kr", false, 200)
	requireText(t, body, "오늘 움직임", "HD현대일렉트릭")
	request(t, h, "GET", "/?market=kr&run="+runID, false, 502)
}

func TestCandidatesRenderWhileMoversSourceFails(t *testing.T) {
	run := testRun("kr")
	movers := &countingMovers{err: errors.New("tape down")}
	h, _ := tabsHandler(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}, movers)
	board := request(t, h, "GET", "/?market=kr&run="+runID, false, 200)
	requireText(t, board, "후보 컷오프")
	rejectText(t, board, "움직임 자료를 불러올 수 없습니다")
	body := request(t, h, "GET", "/movers?market=kr", false, 200)
	requireText(t, body, "움직임 자료를 불러올 수 없습니다")
}

func TestMoversMarketSwitchDropsForeignRun(t *testing.T) {
	data, now := moversFixture()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("kr")
	movers := &countingMovers{data: data}
	h, _ := tabsHandler(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}, movers)
	body := request(t, h, "GET", "/movers?market=kr&run="+runID, false, 200)
	requireText(t, body, `/movers?market=kr&amp;run=`+runID, `/movers?market=us"`, `/?board=buy&amp;market=kr&amp;run=`+runID)
	rejectText(t, body, `/movers?market=us&amp;run=`)
}
