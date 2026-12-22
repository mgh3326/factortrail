package board

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type fakePredictions struct {
	rows    []predictions.Row
	err     error
	filters []predictions.Filter
}

func (f *fakePredictions) List(_ context.Context, filter predictions.Filter) ([]predictions.Row, error) {
	f.filters = append(f.filters, filter)
	return f.rows, f.err
}

func strp(s string) *string { return &s }

// chartPredictionRows are predictions on the synthetic KRW-BTC hourly bars
// (see chartBars). The bars run 00:00Z-11:00Z on 2026-01-02; the 06:00 bar is
// absent, the 08:00 bar has no prices and the 10:00 bar is partly covered.
// The page is read at 12:30Z, so the 12:00 bar is still open.
func chartPredictionRows() []predictions.Row {
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	created := time.Date(2026, 1, 1, 23, 40, 0, 0, time.UTC) // 08:40 KST on 01-02
	row := func(id int64, mode string, hour int, kind, level, prob, author string) predictions.Row {
		return predictions.Row{
			ID: id, CreatedAt: created, Mode: mode, Author: author, Symbol: "UPBIT:BTCKRW", TF: "1h",
			TargetBarOpenAt: day.Add(time.Duration(hour) * time.Hour), CutoffAt: created, Kind: kind, Level: level, Probability: prob,
		}
	}
	hit := row(1, predictions.ModeLive, 1, predictions.KindCloseAbove, "64000000", "0.80", "claude") // close 64,600,000
	hit.Rationale = strp("피벗 저점 지지")
	return []predictions.Row{
		hit,
		row(2, predictions.ModeLive, 2, predictions.KindCloseBelow, "64000000", "0.60", "claude"),  // close 64,550,000: miss
		row(3, predictions.ModeBlind, 3, predictions.KindTouchAbove, "66000000", "0.25", "claude"), // high 64,500,000: miss, level above the plot
		row(4, predictions.ModeLive, 6, predictions.KindCloseAbove, "64000000", "0.50", "claude"),  // no bar: unknown
		row(5, predictions.ModeLive, 8, predictions.KindTouchBelow, "64000000", "0.50", "claude"),  // no prices: unknown
		row(6, predictions.ModeLive, 12, predictions.KindCloseAbove, "64000000", "0.50", "claude"), // 12:00 bar still open: pending, off the plot
		row(7, predictions.ModeLive, 4, predictions.KindTouchAbove, "64350000", "0.90", "codex"),   // high 64,400,000: hit
		{ID: 8, CreatedAt: created, Mode: predictions.ModeLive, Author: "claude", Symbol: "UPBIT:BTCKRW", TF: "4h", TargetBarOpenAt: day, Kind: predictions.KindCloseAbove, Level: "1", Probability: "0.5"},
		row(9, predictions.ModeLive, -24*30, predictions.KindCloseAbove, "1", "0.5", "claude"), // before the 14-day window
	}
}

func predictionChart(t *testing.T, src PredictionSource) (http.Handler, *chartUpstream) {
	t.Helper()
	upstream := newChartUpstream(t)
	reader := predictionscore.Reader{AT: chartProvider(t, upstream)}
	return chartHandler(t, upstream, WithPredictions(src, reader)), upstream
}

func TestChartMarksPredictionsAtTheirTargetBarsAndShowsTheScores(t *testing.T) {
	src := &fakePredictions{rows: chartPredictionRows()}
	h, _ := predictionChart(t, src)
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)

	if len(src.filters) != 1 || src.filters[0].Symbol != "UPBIT:BTCKRW" || src.filters[0].Limit != predictions.MaxListLimit {
		t.Errorf("list filters = %+v, want one read of UPBIT:BTCKRW", src.filters)
	}
	// 6 marks: rows 1-5 and 7. Row 6 (pending, 12:00) lies past the last plotted bar; the 4h row and the old row are not on this chart.
	d := chartJSON(t, body)
	got := map[string]int{}
	blind := 0
	var tips []string
	for _, m := range d.Marks {
		got[m.Result]++
		tips = append(tips, m.Tip)
		if m.Blind {
			blind++
		}
	}
	for result, want := range map[string]int{"hit": 2, "miss": 2, "unknown": 2, "pending": 0} {
		if got[result] != want {
			t.Errorf("marks with result %s = %d, want %d", result, got[result], want)
		}
	}
	if len(d.Marks) != 6 || blind != 1 {
		t.Errorf("marks = %d (blind %d), want 6 (blind 1)", len(d.Marks), blind)
	}
	requireText(t, body, "예측 1건은 대상 봉이 이 차트 구간 밖이라 표시하지 않았습니다")
	// Tooltip of the hit: mode, author, kind and level, probability, result, bar prices, rationale, created_at in KST.
	all := strings.Join(tips, "\n")
	requireText(t, all,
		"01-02 10:00 대상 봉 · 라이브 · claude · 종가 64,000,000 초과 · 확률 0.80 · 적중 · 대상 봉 고 64700000 저 64400000 종 64600000 · 근거: 피벗 저점 지지 · 작성 01-02 08:40 KST",
		"블라인드 · claude · 고가 66,000,000 이상 터치 · 확률 0.25 · 실패",
		"불명 (대상 봉이 저장되어 있지 않음)",
		"불명 (대상 봉의 가격이나 분봉 범위를 확인하지 못함)",
	)
	// The panel: live and blind in separate rows, the blind one labelled.
	requireText(t, body, `aria-label="예측 채점"`, `<th scope="row">블라인드</th>`, `<th scope="row">라이브</th>`, "Brier")
	if got := strings.Count(body, `data-mode="live"`); got != 2 { // claude and codex
		t.Errorf("live panel rows = %d, want 2", got)
	}
	if got := strings.Count(body, `<tr class="blind" data-mode="blind">`); got != 1 {
		t.Errorf("blind panel rows = %d, want 1", got)
	}
	// claude live: rows 1,2,4,5,6 -> hit, miss, unknown, unknown, pending. hit rate 1/2, Brier ((1-.8)^2+(.6)^2)/2 = .2.
	requireText(t, body,
		`<td>claude</td><td>5</td><td>1</td><td>1</td><td>1</td><td>2</td><td>50.0%</td><td>0.580</td><td>0.2000</td>`,
		`<td>codex</td><td>1</td><td>1</td><td>0</td><td>0</td><td>0</td><td>100.0%</td><td>0.900</td><td>0.0100</td>`,
		`<td>claude</td><td>1</td><td>0</td><td>1</td><td>0</td><td>0</td><td>0.0%</td><td>0.250</td><td>0.0625</td>`,
	)
	rejectText(t, body, "NaN")
}

func TestChartPredictionsAreHiddenWithoutAStoreOrOnTheDailyChart(t *testing.T) {
	// No store configured.
	upstream := newChartUpstream(t)
	body := request(t, chartHandler(t, upstream), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	rejectText(t, body, `"marks"`, "예측 채점", "예측 표시")
	// A store, but the 1d chart carries no predictions and does not read them.
	src := &fakePredictions{rows: chartPredictionRows()}
	h, _ := predictionChart(t, src)
	body = request(t, h, http.MethodGet, chartPath+"1d", true, http.StatusOK)
	rejectText(t, body, `"marks"`, "예측 채점")
	if len(src.filters) != 0 {
		t.Errorf("1d chart read predictions: %+v", src.filters)
	}
	// A store with nothing for this symbol draws nothing.
	h, _ = predictionChart(t, &fakePredictions{})
	rejectText(t, request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK), `"marks"`, "예측 채점")
}

func TestChartStillDrawsWhenPredictionsCannotBeRead(t *testing.T) {
	h, _ := predictionChart(t, &fakePredictions{err: errors.New("db password=hunter2")})
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, `class="chart-canvas"`, "예측을 불러오지 못했습니다")
	rejectText(t, body, "hunter2", `"marks"`, "예측 채점")
}

const predictionSlotOpen = `<div class="chart-prediction-scores-slot">`

// predictionSlot returns the inner HTML of the panel's prediction scores slot.
func predictionSlot(t *testing.T, body string) string {
	t.Helper()
	start := strings.Index(body, predictionSlotOpen)
	if start < 0 {
		t.Fatalf("no prediction scores slot in %.300s", body)
	}
	rest := body[start+len(predictionSlotOpen):]
	depth, pos := 1, 0
	for {
		open := strings.Index(rest[pos:], "<div")
		closeAt := strings.Index(rest[pos:], "</div>")
		if closeAt < 0 {
			t.Fatalf("unterminated prediction scores slot in %.300s", body)
		}
		if open >= 0 && open < closeAt {
			depth++
			pos += open + len("<div")
			continue
		}
		depth--
		if depth == 0 {
			return rest[:pos+closeAt]
		}
		pos += closeAt + len("</div>")
	}
}

func decodePredictionPoll(t *testing.T, h http.Handler, path string) chartPoll {
	t.Helper()
	body := request(t, h, http.MethodGet, path, false, http.StatusOK)
	var poll chartPoll
	if err := json.Unmarshal([]byte(body), &poll); err != nil {
		t.Fatalf("decode poll: %v", err)
	}
	return poll
}

// slowPredictionStore answers only when the first read is given up, then
// returns its rows on later polls.
type slowPredictionStore struct {
	rows  []predictions.Row
	calls int
}

func (s *slowPredictionStore) List(ctx context.Context, _ predictions.Filter) ([]predictions.Row, error) {
	s.calls++
	if s.calls == 1 {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.rows, nil
}

// Acceptance 1: a store slower than the first paint leaves the failure line in
// the slot, and the poll that follows fills the table and the marks from one view.
func TestChartPredictionScoresSlotFillsOnThePollAfterASlowStore(t *testing.T) {
	shortPaint(t, 40*time.Millisecond)
	store := &slowPredictionStore{rows: chartPredictionRows()}
	h, _ := predictionChart(t, store)
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	const failure = `<p class="muted chart-note">예측 채점을 읽지 못했습니다 · 다음 갱신 때 다시 읽습니다</p>`
	if got := predictionSlot(t, body); got != failure {
		t.Fatalf("panel slot = %q, want the failure line", got)
	}
	poll := decodePredictionPoll(t, h, "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h")
	if poll.Data == nil || len(poll.Data.Marks) == 0 {
		t.Fatalf("poll data has no marks: %+v", poll.Data)
	}
	requireText(t, poll.ScoresHTML, `role="group" aria-label="예측 채점"`, `<th scope="row">라이브</th>`, `<td>claude</td><td>5</td><td>1</td><td>1</td><td>1</td><td>2</td>`)
	if store.calls != 2 {
		t.Fatalf("prediction store calls = %d, want 2 (first paint and poll)", store.calls)
	}
}

// Acceptance 2: each other answer of the store leaves the panel's slot equal
// to the scores_html of a poll with the same answer.
func TestChartPredictionScoresSlotMatchesPollAcrossRows(t *testing.T) {
	cases := []struct {
		name  string
		store PredictionSource
		tf    string
		empty bool
	}{
		{"rows", &fakePredictions{rows: chartPredictionRows()}, "1h", false},
		{"no rows", &fakePredictions{}, "1h", true},
		{"store error", &fakePredictions{err: errors.New("db password=hunter2")}, "1h", true},
		{"4h chart", &fakePredictions{rows: chartPredictionRows()}, "4h", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := predictionChart(t, tc.store)
			body := request(t, h, http.MethodGet, chartPath+tc.tf, true, http.StatusOK)
			slot := predictionSlot(t, body)
			poll := decodePredictionPoll(t, h, "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf="+tc.tf)
			if poll.Data == nil {
				t.Fatal("poll had no data")
			}
			if slot != poll.ScoresHTML {
				t.Fatalf("panel slot != poll scores_html:\nslot: %q\npoll: %q", slot, poll.ScoresHTML)
			}
			if tc.empty != (slot == "") {
				t.Fatalf("slot empty = %v, want %v: %q", slot == "", tc.empty, slot)
			}
			rejectText(t, body, "hunter2")
			rejectText(t, poll.ScoresHTML, "hunter2")
			if !tc.empty {
				requireText(t, slot, `aria-label="예측 채점"`, `<th scope="row">라이브</th>`)
			}
		})
	}
}

// Acceptance 2, futures row: a USD-M futures chart has the empty slot and no
// prediction read.
func TestChartPredictionScoresSlotIsEmptyOnFutures(t *testing.T) {
	reader, _ := klineFixtureReader(t)
	run := cryptoRun("binance", autotrader.ScoringRow{Symbol: "BTCUSDT", Name: "Bitcoin"})
	nowFunc = func() time.Time { return time.Date(2025, 12, 13, 10, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = time.Now })
	store := &fakePredictions{rows: []predictions.Row{{ID: 1, Symbol: "BTCUSDT", Kind: predictions.KindCloseAbove, Level: "100", Probability: "0.7"}}}
	h, err := New(&fixture{run: run}, WithChart(newChartUpstream(t)),
		WithBinance(&fakeBinance{klines: reader}), WithBinanceUSDm(&fakeBinance{klines: reader}),
		WithPredictions(store, nil))
	if err != nil {
		t.Fatal(err)
	}
	const query = "?market=binance&product=futures&symbol=BTCUSDT&tf=1h"
	body := request(t, h, http.MethodGet, "/symbol/chart"+query, true, http.StatusOK)
	slot := predictionSlot(t, body)
	poll := decodePredictionPoll(t, h, "/symbol/chart/data"+query)
	if poll.Data == nil || slot != "" || poll.ScoresHTML != "" {
		t.Fatalf("futures slot = %q, poll scores_html = %q, data nil = %v", slot, poll.ScoresHTML, poll.Data == nil)
	}
	if len(store.filters) != 0 {
		t.Fatalf("futures chart read predictions: %+v", store.filters)
	}
}

// Acceptance 3: the block with rows is byte-identical to ef42d44's markup.
func TestChartPredictionScoresBlockIsByteIdentical(t *testing.T) {
	h, _ := predictionChart(t, &fakePredictions{rows: chartPredictionRows()})
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	legacy := `<div class="chart-scores" role="group" aria-label="예측 채점">
    <h3>예측 채점 <small class="muted">이 차트 구간 · 라이브와 블라인드는 합치지 않습니다</small></h3>
    <div class="chart-scores-table"><table>
      <thead><tr><th scope="col">구분</th><th scope="col">작성자</th><th scope="col">건수</th><th scope="col">적중</th><th scope="col">실패</th><th scope="col">진행 중</th><th scope="col">불명</th><th scope="col">적중률</th><th scope="col">평균 확률</th><th scope="col">Brier</th></tr></thead>
      <tbody><tr class="blind" data-mode="blind"><th scope="row">블라인드</th><td>claude</td><td>1</td><td>0</td><td>1</td><td>0</td><td>0</td><td>0.0%</td><td>0.250</td><td>0.0625</td></tr><tr data-mode="live"><th scope="row">라이브</th><td>claude</td><td>5</td><td>1</td><td>1</td><td>1</td><td>2</td><td>50.0%</td><td>0.580</td><td>0.2000</td></tr><tr data-mode="live"><th scope="row">라이브</th><td>codex</td><td>1</td><td>1</td><td>0</td><td>0</td><td>0</td><td>100.0%</td><td>0.900</td><td>0.0100</td></tr></tbody>
    </table></div>
    <p class="muted chart-note">적중률은 적중÷(적중+실패), Brier는 채점된 예측만 · 대상 봉이 없거나 가격을 모르면 불명이며 실패로 세지 않습니다</p>
  </div>`
	if got := predictionSlot(t, body); got != legacy {
		t.Fatalf("score block changed:\n got: %q\nwant: %q", got, legacy)
	}
}

func TestChartPredictionsReuseBarsWithoutAnATScoringReader(t *testing.T) {
	upstream := newChartUpstream(t)
	src := &fakePredictions{rows: chartPredictionRows()[:2]}
	h := chartHandler(t, upstream, WithPredictions(src, nil))
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, `<td>claude</td><td>2</td><td>1</td><td>1</td><td>0</td><td>0</td>`)
	if _, calls := upstream.seen(); calls != 0 {
		t.Fatalf("AT calls = %d", calls)
	}
}
