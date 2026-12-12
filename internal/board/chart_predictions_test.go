package board

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/predictionscore"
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

func TestChartPredictionsUnknownWhenBarsCannotBeRead(t *testing.T) {
	upstream := newChartUpstream(t)
	src := &fakePredictions{rows: chartPredictionRows()[:2]}
	// No bar reader: the scores are unknown, never a miss.
	h := chartHandler(t, upstream, WithPredictions(src, nil))
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, "대상 봉을 읽는 소스가 설정되지 않음", `<td>claude</td><td>2</td><td>0</td><td>0</td><td>0</td><td>2</td><td>—</td>`)
	for _, m := range chartJSON(t, body).Marks {
		if m.Result != "unknown" {
			t.Errorf("mark result = %q, want unknown (never a miss without bars)", m.Result)
		}
	}
}
