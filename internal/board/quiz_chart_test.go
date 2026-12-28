package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// quizBarSource is a synthetic chart API: every asked minute or day is a
// confirmed bar unless gone says it is not collected. A direct 1h or 4h bar is
// the fold of the same minutes.
type quizBarSource struct {
	mu      sync.Mutex
	queries []chartapi.Query
	gone    func(time.Time) bool
	noTrade func(time.Time) bool
	err     error
}

func (f *quizBarSource) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	f.mu.Lock()
	f.queries = append(f.queries, q)
	f.mu.Unlock()
	if f.err != nil {
		return chartapi.Response{}, f.err
	}
	if q.Interval.Direct() {
		return directOfMinutes(ctx, q, minuteSource(f.answer))
	}
	return f.answer(ctx, q)
}

// answer is Bars for a minute or day query, without recording it.
func (f *quizBarSource) answer(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	step := time.Minute
	if q.Interval == chartapi.Interval1d {
		step = 24 * time.Hour
	}
	var out chartapi.Response
	for at := q.From; at.Before(q.To); at = at.Add(step) {
		if f.gone != nil && f.gone(at) {
			out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: chartapi.StatusNotCollected})
			continue
		}
		if f.noTrade != nil && f.noTrade(at) {
			out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: chartapi.StatusNoTrade})
			continue
		}
		// The high and low move with the hour, so a folded bar has a range.
		h := strconv.Itoa(at.Hour())
		out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: chartapi.StatusConfirmed,
			Bar: &chartapi.Bar{Open: "100", High: "1" + h + "9", Low: "9" + h, Close: "101", Volume: "1"}})
	}
	return out, nil
}

// latest is the end of the newest range asked.
func (f *quizBarSource) latest() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out time.Time
	for _, q := range f.queries {
		if q.To.After(out) {
			out = q.To
		}
	}
	return out
}

type quizPageFixture struct {
	QuizStore
	detail predictions.QuizDetail
}

func (f quizPageFixture) QuizQuestionByID(context.Context, int64) (predictions.QuizDetail, error) {
	return f.detail, nil
}

var (
	quizCutoff = time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)
	quizUntil  = time.Date(2026, 5, 22, 0, 0, 0, 0, time.UTC)
)

func quizAt(hoursBeforeCutoff int) string {
	return quizCutoff.Add(-time.Duration(hoursBeforeCutoff) * time.Hour).Format(time.RFC3339)
}

// quizAllKinds is a 1h question with one item of each kind. Every value that
// must not show before the reveal starts with "secret" or is a marked price.
func quizAllKinds() predictions.QuizDetail {
	anchor := func(hours int, rest string) string { return `{"bar_open_at":"` + quizAt(hours) + `"` + rest + `}` }
	evidence := func(anchors ...string) json.RawMessage {
		return json.RawMessage(`{"anchors":[` + strings.Join(anchors, ",") + `]}`)
	}
	item := func(seq int, concept, kind, key string, ev json.RawMessage, explanation string) predictions.QuizItemRow {
		return predictions.QuizItemRow{Seq: seq, Concept: concept, Kind: kind, AnswerKey: json.RawMessage(key), Evidence: ev, Explanation: explanation}
	}
	d := predictions.QuizDetail{
		Question: predictions.QuizQuestionRow{ID: 9, Author: "secret-writer", Symbol: "UPBIT:BTCKRW", TF: "1h",
			CutoffAt: quizCutoff, OutcomeUntil: quizUntil, Mode: predictions.QuizResolved, Prompt: "문제 본문입니다"},
		Items: []predictions.QuizItemRow{
			item(1, "order_block", predictions.QuizIdentify,
				`{"concept":"order_block","anchors":[{"bar_open_at":"`+quizAt(30)+`","price":"111.111"}],"tolerance_pct":"0.5"}`,
				evidence(anchor(30, `,"price":"95","price_high":"105","kind":"zone","label":"secret 매수 박스"`)), "secret 첫째 설명"),
			item(2, "support_resistance", predictions.QuizLevel, `{"field":"stop","price":"92.222","tolerance_pct":"0.5"}`,
				evidence(anchor(20, `,"price":"92.222","kind":"level","label":"secret 지지선"`)), "secret 둘째 설명"),
			item(3, "risk_reward", predictions.QuizPlan, `{"entry":"100","stop":"95","tp1":"110","tp2":"120","decision":"enter","tolerance_pct":{}}`,
				evidence(anchor(15, `,"price":"100","kind":"entry","label":"secret 진입"`), anchor(15, `,"price":"95","kind":"stop","label":"secret 손절"`),
					anchor(14, `,"price":"110","kind":"target","label":"secret 목표"`)), "secret 셋째 설명"),
			item(4, "fakeout", predictions.QuizYesNo, `{"value":false}`,
				evidence(anchor(10, `,"price":"119","kind":"wick","label":"secret 꼬리"`), anchor(9, `,"kind":"bar","label":"secret 봉"`)), "secret 넷째 설명"),
			item(5, "trendline", predictions.QuizChoice, `{"options":["공개 보기 가","공개 보기 나","공개 보기 다"],"correct":[1]}`,
				evidence(anchor(8, "")), "secret 다섯째 설명"),
			item(6, "custom_idea", predictions.QuizFree, `{"text":"secret 모범 답"}`,
				evidence(anchor(7, `,"price":"100"`)), ""),
			item(7, "trap", predictions.QuizOutcomeGuess, `{"direction":"down"}`,
				evidence(anchor(6, "")), "secret 일곱째 설명"),
		},
	}
	d.Items[6].FirstHit = json.RawMessage(`{"entry":"101.5","stop":"103","target":"97"}`)
	return d
}

func revealed(d predictions.QuizDetail) predictions.QuizDetail {
	at := quizUntil.Add(time.Hour)
	d.RevealedAt = &at
	return d
}

func quizPageBody(t *testing.T, detail predictions.QuizDetail, src chartapi.Source) string {
	t.Helper()
	opts := []Option{WithQuiz(quizPageFixture{detail: detail})}
	if src != nil {
		opts = append(opts, WithQuizBars(src))
	}
	h, err := New(&fixture{}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "https://board.example/quiz/9", nil)
	r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: "operator@example.com"}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /quiz/9 = %d %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

// quizChartBody is the JSON of GET /quiz/9/chart with fill, for the state the
// question is in.
func quizChartBody(t *testing.T, detail predictions.QuizDetail, src chartapi.Source) string {
	t.Helper()
	opts := []Option{WithQuiz(quizPageFixture{detail: detail})}
	if src != nil {
		opts = append(opts, WithQuizBars(src))
	}
	h, err := New(&fixture{}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	drawn := "0"
	if detail.RevealedAt != nil {
		drawn = "1"
	}
	r := httptest.NewRequest(http.MethodGet, "https://board.example/quiz/9/chart?fill=1&revealed="+drawn, nil)
	r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: "operator@example.com"}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /quiz/9/chart = %d %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

func quizFilled(t *testing.T, detail predictions.QuizDetail, src chartapi.Source) quizChartReply {
	t.Helper()
	var out quizChartReply
	if err := json.Unmarshal([]byte(quizChartBody(t, detail, src)), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// quizSeed is the chart of one filled read.
func quizSeed(t *testing.T, detail predictions.QuizDetail, src chartapi.Source) quizChart {
	t.Helper()
	reply := quizFilled(t, detail, src)
	if reply.Chart == nil {
		t.Fatalf("no chart: %q", reply.Notes)
	}
	return *reply.Chart
}

func barTime(b jBar) time.Time { return time.Unix(b.T, 0).UTC() }

func TestQuizChartStopsAtTheCutoffBeforeTheReveal(t *testing.T) {
	src := &quizBarSource{}
	chart := quizSeed(t, quizAllKinds(), src)
	first, last := barTime(chart.Bars[0]), barTime(chart.Bars[len(chart.Bars)-1])
	if last.Add(time.Hour) != quizCutoff {
		t.Fatalf("last bar opens %s, want the one closing at the cutoff %s", last, quizCutoff)
	}
	// The 500 bars a writer can read at the cutoff, and 20 of context.
	if len(chart.Bars) != 520 || first != quizCutoff.Add(-520*time.Hour) {
		t.Fatalf("history = %d bars from %s, want 520", len(chart.Bars), first)
	}
	if src.latest().After(quizCutoff) {
		t.Fatalf("bars up to %s were read before the reveal", src.latest())
	}
	if chart.Bars[0].S != "ok" || chart.Bars[0].O == "" || chart.Cutoff != 0 || chart.Spots != nil || chart.Plans != nil {
		t.Fatalf("seed before the reveal = %+v", chart)
	}
	if q := src.queries[0]; q.Market != "crypto" || q.Venue != "upbit" || q.Symbol != "KRW-BTC" || q.Interval != chartapi.Interval1h {
		t.Fatalf("query = %+v", q)
	}
}

func TestQuizChartCoversTheEarliestAnchorWithContext(t *testing.T) {
	with := func(evidenceHours, keyHours int) predictions.QuizDetail {
		d := quizAllKinds()
		d.Items = d.Items[:1]
		d.Items[0].Evidence = json.RawMessage(`{"anchors":[{"bar_open_at":"` + quizAt(evidenceHours) + `","kind":"bar"}]}`)
		d.Items[0].AnswerKey = json.RawMessage(`{"concept":"order_block","anchors":[{"bar_open_at":"` + quizAt(keyHours) + `"}],"tolerance_pct":"0.5"}`)
		return d
	}
	covered := func(name string, d predictions.QuizDetail, hours int) {
		chart := quizSeed(t, d, &quizBarSource{})
		if want := quizCutoff.Add(-time.Duration(hours+quizContextBars) * time.Hour); barTime(chart.Bars[0]).After(want) {
			t.Errorf("%s: chart starts %s, want %s or earlier", name, barTime(chart.Bars[0]), want)
		}
	}
	// The oldest bar one chart_bars_until read at the cutoff can cite.
	covered("unrevealed, oldest readable bar", with(500, 500), 500)
	// Further back than that the revealed chart still reaches the spot, and the
	// identify key's anchor.
	covered("revealed, older evidence", revealed(with(700, 30)), 700)
	covered("revealed, older key anchor", revealed(with(30, 900)), 900)

	d := with(500, 500)
	d.Question.TF = "12h"
	d.Items[0].Evidence = json.RawMessage(`{"anchors":[{"bar_open_at":"` + quizCutoff.Add(-167*12*time.Hour).Format(time.RFC3339) + `","kind":"bar"}]}`)
	covered("unrevealed 12h", d, 167*12)
}

func TestQuizChartReadsFurtherBackUntilSixtyStoredBars(t *testing.T) {
	// Only one bar in ten of the last ten days is stored.
	recent := quizCutoff.Add(-520 * time.Hour)
	src := &quizBarSource{gone: func(at time.Time) bool { return !at.Before(recent) && (at.Unix()/3600)%10 != 0 }}
	chart := quizSeed(t, quizAllKinds(), src)
	stored := 0
	for _, b := range chart.Bars {
		if b.S == "ok" {
			stored++
		}
	}
	if stored < quizMinBars || len(chart.Bars) <= 520 {
		t.Fatalf("stored = %d of %d slots, want at least %d", stored, len(chart.Bars), quizMinBars)
	}
}

// Desired 2: nothing from the keys, evidence, labels or explanations reaches the
// page or its chart before the reveal, and the page asks only its chart for data.
func TestQuizPageBeforeRevealHoldsNothingFromTheKeys(t *testing.T) {
	body := quizPageBody(t, quizAllKinds(), &quizBarSource{})
	// The page's own content: the site menu names some concepts itself.
	_, main, ok := strings.Cut(body, "<main>")
	if !ok {
		t.Fatal("no main")
	}
	// The rule cards say the same words on every question (hk 10755), two of
	// them concept names.
	main = regexp.MustCompile(`(?s)<details class="quiz-rules">.*?</details>`).ReplaceAllString(main, "")
	chart := quizChartBody(t, quizAllKinds(), &quizBarSource{})
	for _, secret := range []string{
		"secret", "111.111", "92.222", "order_block", "support_resistance", "risk_reward", "fakeout", "trendline", "custom_idea",
		"오더블록", "지지와 저항", "손익비", "거짓 돌파", "answer_key", "anchors", "price_high", "quiz-card", `"spots"`, `"plans"`, `"mine"`,
		"cutoff_t", "정답", "근거",
	} {
		if strings.Contains(main, secret) || strings.Contains(html.UnescapeString(main), secret) {
			t.Errorf("unrevealed page holds %q", secret)
		}
		if strings.Contains(chart, secret) {
			t.Errorf("unrevealed chart holds %q", secret)
		}
	}
	if !strings.Contains(main, `data-chart-url="/quiz/9/chart?revealed=0"`) || strings.Contains(body, "data-data-url") || strings.Contains(body, "hx-get") {
		t.Error("the unrevealed page does not ask its chart alone")
	}
	for _, src := range regexp.MustCompile(`<script[^>]* src="([^"]+)"`).FindAllStringSubmatch(body, -1) {
		if !strings.HasPrefix(src[1], "/assets/") {
			t.Errorf("unrevealed page loads %q", src[1])
		}
	}

	// The page is the same whatever the keys, evidence and explanations say, and
	// however far back their anchors lie.
	other := quizAllKinds()
	for i := range other.Items {
		other.Items[i].Concept, other.Items[i].Explanation = "other_concept", "다른 설명"
		other.Items[i].Evidence = json.RawMessage(`{"anchors":[{"bar_open_at":"` + quizAt(900) + `","price":"100","kind":"level","label":"다른 이름"}]}`)
	}
	other.Items[0].AnswerKey = json.RawMessage(`{"concept":"other_concept","anchors":[{"bar_open_at":"` + quizAt(1200) + `"}],"tolerance_pct":"1"}`)
	other.Items[1].AnswerKey = json.RawMessage(`{"field":"stop","price":"1","tolerance_pct":"0.5"}`)
	other.Items[2].AnswerKey = json.RawMessage(`{"entry":"1","stop":"2","tp1":"0.5","decision":"pass"}`)
	if second := quizPageBody(t, other, &quizBarSource{}); second != body {
		t.Error("the unrevealed page depends on the answer keys or evidence")
	}
	if second := quizChartBody(t, other, &quizBarSource{}); second != chart {
		t.Error("the unrevealed chart depends on the answer keys or evidence")
	}
}

func TestQuizPageAfterRevealDrawsOutcomeSpotsAndPlan(t *testing.T) {
	src := &quizBarSource{}
	chart := quizSeed(t, revealed(quizAllKinds()), src)
	last := barTime(chart.Bars[len(chart.Bars)-1])
	if last.Add(time.Hour) != quizUntil || src.latest().After(quizUntil) {
		t.Fatalf("last bar opens %s, read to %s, want outcome_until %s", last, src.latest(), quizUntil)
	}
	if chart.Cutoff != quizCutoff.Unix() {
		t.Fatalf("cutoff line at %d, want %d", chart.Cutoff, quizCutoff.Unix())
	}
	slot := func(hours int) int64 { return quizCutoff.Add(-time.Duration(hours) * time.Hour).Unix() }
	want := []quizSpot{
		{N: 1, Item: 1, Shape: "zone", Kind: "zone", T: slot(30), Price: "95", High: "105"},
		{N: 2, Item: 2, Shape: "line", Kind: "level", T: slot(20), Price: "92.222"},
		{N: 3, Item: 3, Shape: "line", Kind: "entry", T: slot(15), Price: "100"},
		{N: 4, Item: 3, Shape: "line", Kind: "stop", T: slot(15), Price: "95"},
		{N: 5, Item: 3, Shape: "line", Kind: "target", T: slot(14), Price: "110"},
		{N: 6, Item: 4, Shape: "bar", Kind: "wick", T: slot(10), Price: "119"},
		{N: 7, Item: 4, Shape: "bar", Kind: "bar", T: slot(9)},
		{N: 8, Item: 5, Shape: "bar", T: slot(8)},
		{N: 9, Item: 6, Shape: "bar", T: slot(7), Price: "100"},
		{N: 10, Item: 7, Shape: "bar", T: slot(6)},
	}
	if len(chart.Spots) != len(want) {
		t.Fatalf("spots = %+v", chart.Spots)
	}
	for i := range want {
		if chart.Spots[i] != want[i] {
			t.Errorf("spot %d = %+v, want %+v", i+1, chart.Spots[i], want[i])
		}
	}
	plan := quizPlan{Item: 3, From: quizCutoff.Unix(), Entry: "100", Stop: "95", TP1: "110", TP2: "120", R: "2", Decision: "진입"}
	if len(chart.Plans) != 1 || chart.Plans[0] != plan {
		t.Errorf("plans = %+v, want %+v", chart.Plans, plan)
	}
}

func TestQuizPageAfterRevealHasOneCardPerSpot(t *testing.T) {
	body := quizPageBody(t, revealed(quizAllKinds()), &quizBarSource{})
	cards := regexp.MustCompile(`(?s)<button type="button" class="quiz-card" data-spot="(\d+)" aria-pressed="false">(.*?)</button>`).FindAllStringSubmatch(body, -1)
	want := [][]string{
		{"오더블록", "secret 매수 박스"},
		{"지지와 저항", "secret 지지선"},
		{"손익비", "secret 진입"},
		{"손익비", "secret 손절"},
		{"손익비", "secret 목표"},
		{"거짓 돌파", "secret 꼬리"},
		{"거짓 돌파", "secret 봉"},
		{"추세선", "근거 봉 2026-05-20 13:00 KST"},
		{"custom_idea", "근거 봉 2026-05-20 14:00 KST"},
		{"트랩(함정)", "근거 봉 2026-05-20 15:00 KST"},
	}
	if len(cards) != len(want) {
		t.Fatalf("cards = %d, want %d: %s", len(cards), len(want), body)
	}
	for i, card := range cards {
		if card[1] != strconv.Itoa(i+1) {
			t.Errorf("card %d is numbered %s", i+1, card[1])
		}
		for _, text := range want[i] {
			if !strings.Contains(html.UnescapeString(card[2]), text) {
				t.Errorf("card %d lacks %q: %s", i+1, text, card[2])
			}
		}
	}
	// An item's explanation shows once, however many spots it has.
	for _, text := range []string{"첫째", "둘째", "셋째", "넷째", "다섯째", "일곱째"} {
		if n := strings.Count(body, "secret "+text+" 설명"); n != 1 {
			t.Errorf("explanation %s shows %d times", text, n)
		}
	}
	// The chart comes first, then its cards.
	if strings.Index(body, "quiz-chart-canvas") > strings.Index(body, `class="quiz-cards"`) {
		t.Error("the cards are not below the chart")
	}
}

func TestQuizPageShowsAnswerKeysInKorean(t *testing.T) {
	body := html.UnescapeString(quizPageBody(t, revealed(quizAllKinds()), &quizBarSource{}))
	rows := func(pairs ...string) string {
		out := ""
		for i := 0; i < len(pairs); i += 2 {
			out += "<dt>" + pairs[i] + "</dt><dd>" + pairs[i+1] + "</dd>"
		}
		return `<dl class="quiz-key">` + out + `</dl>`
	}
	for kind, want := range map[string]string{
		"identify": rows("개념", "오더블록", "위치 1", "2026-05-19 15:00 KST · 111.111", "허용 오차", "2봉 이내 · 가격 0.5%"),
		"level":    rows("손절가", "92.222", "허용 오차", "0.5%"),
		"plan":     rows("결정", "진입", "진입", "100", "손절", "95", "1차 목표", "110", "2차 목표", "120", "손익비(R)", "2"),
		"yes_no":   rows("정답", "아니요"),
		"choice":   rows("정답 · 2번", "공개 보기 나", "다른 보기", "1번 공개 보기 가 / 3번 공개 보기 다"),
		"free":     rows("모범 답안", "secret 모범 답"),
		"outcome":  rows("방향", "하락", "판정 가격", "진입 101.5 · 손절 103 · 목표 97", "먼저 닿는 곳", "공개 때 저장한 판정이 없습니다."),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("%s key is not %s", kind, want)
		}
	}
	// No raw key JSON.
	for _, raw := range []string{`"value":false`, `"options"`, `"tolerance_pct"`, `"decision":"enter"`, `"direction"`, `"field"`} {
		if strings.Contains(body, raw) {
			t.Errorf("revealed page shows raw key %s", raw)
		}
	}
}

func TestQuizChartFoldsTwelveHourBarsFromFourHourBars(t *testing.T) {
	d := quizAllKinds()
	d.Question.TF = "12h"
	d.Items = d.Items[:1]
	d.Items[0].Evidence = json.RawMessage(`{"anchors":[{"bar_open_at":"2026-05-19T12:00:00Z","kind":"bar"}]}`)
	// One 4h part of the bar that opens 05-18 00:00 is not stored.
	hole := time.Date(2026, 5, 18, 4, 0, 0, 0, time.UTC)
	src := &quizBarSource{gone: func(at time.Time) bool { return at.Equal(hole) }}
	reply := quizFilled(t, d, src)
	chart := *reply.Chart
	last := chart.Bars[len(chart.Bars)-1]
	if len(chart.Bars) != 187 || !barTime(last).Equal(quizCutoff.Add(-12*time.Hour)) {
		t.Fatalf("12h bars = %d, last %s", len(chart.Bars), barTime(last))
	}
	// 100 is the first 4h open; the high and low span the three parts.
	if last.S != "ok" || last.O != "100" || last.H != "1119" || last.L != "90" || last.C != "101" {
		t.Fatalf("folded bar = %+v", last)
	}
	for _, b := range chart.Bars {
		if want := barTime(b).Equal(time.Date(2026, 5, 18, 0, 0, 0, 0, time.UTC)); (b.S != "ok") != want {
			t.Errorf("bar %s is %q", barTime(b), b.S)
		}
	}
	if !slices.Contains(reply.Notes, "앞쪽 참고 봉 1개가 저장되어 있지 않습니다.") {
		t.Errorf("the missing bar is not reported: %q", reply.Notes)
	}
}

func TestQuizPageKeepsItsTextWhenBarsAreMissing(t *testing.T) {
	none := &quizBarSource{gone: func(time.Time) bool { return true }}
	failing := &quizBarSource{err: chartapi.ErrUnavailable}
	other := quizAllKinds()
	other.Question.Symbol = "UPBIT:ETHBTC"
	for name, c := range map[string]struct {
		detail predictions.QuizDetail
		src    chartapi.Source
		note   string
	}{
		"no stored bars":        {quizAllKinds(), none, "이 구간의 저장 봉이 없어 차트가 없습니다."},
		"revealed, no bars":     {revealed(quizAllKinds()), none, "이 구간의 저장 봉이 없어 차트가 없습니다."},
		"read failed":           {quizAllKinds(), failing, "저장 봉을 읽지 못해 차트가 없습니다."},
		"no chart API":          {quizAllKinds(), nil, "저장 봉 조회가 설정되지 않아 차트가 없습니다."},
		"series it cannot read": {other, &quizBarSource{}, "이 종목은 저장 봉이 없어 차트를 그릴 수 없습니다."},
	} {
		body := quizPageBody(t, c.detail, c.src)
		reply := quizFilled(t, c.detail, c.src)
		if !strings.Contains(body, "문제 본문입니다") || len(reply.Notes) != 1 || !strings.HasPrefix(reply.Notes[0], c.note) {
			t.Errorf("%s: page lacks the prompt, or notes = %q, want %q", name, reply.Notes, c.note)
		}
		if reply.Chart != nil {
			t.Errorf("%s: a chart is answered", name)
		}
		if c.detail.RevealedAt != nil && (!strings.Contains(body, `data-spot="10"`) || !strings.Contains(body, "손익비(R)")) {
			t.Errorf("%s: the revealed text is gone", name)
		}
	}
	// Some bars missing: the chart is drawn and the page says so.
	gap := quizCutoff.Add(-5 * time.Hour)
	reply := quizFilled(t, quizAllKinds(), &quizBarSource{gone: func(at time.Time) bool { return at.Truncate(time.Hour).Equal(gap) }})
	if !slices.Contains(reply.Notes, "앞쪽 참고 봉 1개가 저장되어 있지 않습니다.") || reply.Chart.Bars[515].S != "unknown" {
		t.Errorf("a missing bar is not shown as a gap: %q", reply.Notes)
	}
}

func TestQuizPageReportsStoredGapTimesAgainstCitedWindow(t *testing.T) {
	step := 4 * time.Hour
	cut := quizCutoff.UTC().Truncate(step)
	first, last := cut.Add(-5*step), cut.Add(-2*step)
	src := &quizBarSource{gone: func(at time.Time) bool {
		return at.Truncate(step).Equal(first) || at.Equal(last.Add(time.Minute))
	}}
	for _, tc := range []struct {
		name, prompt string
		want, absent []string
	}{
		{"inside", first.Add(-step).In(kst).Format("1월 2일 15:04") + " KST부터 " +
			first.Add(step).Format("2006-01-02T15:04Z07:00") + " 봉까지",
			[]string{"문제 구간에 저장되지 않은 봉이 1개 있습니다. 봉 시작 " + quizBarTime(first) + ".", "앞쪽 참고 봉 1개가 저장되어 있지 않습니다."},
			[]string{"문제 구간의 봉은 모두 있습니다."}},
		{"outside", cut.Add(-step).Format(time.RFC3339) + " 봉",
			[]string{"앞쪽 참고 봉 2개가 저장되어 있지 않습니다.", "문제 구간의 봉은 모두 있습니다."}, []string{"문제 구간에 저장되지 않은"}},
		{"uncited", "차트를 보세요.", []string{"앞쪽 참고 봉 2개가 저장되어 있지 않습니다."}, []string{"문제 구간"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := quizAllKinds()
			d.Question.TF, d.Question.Prompt = "4h", tc.prompt
			notes := strings.Join(quizFilled(t, d, src).Notes, "\n")
			for _, want := range tc.want {
				if !strings.Contains(notes, want) {
					t.Errorf("missing notice text %q", want)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(notes, absent) {
					t.Errorf("unexpected notice text %q", absent)
				}
			}
		})
	}
}

// The after-cutoff reads fail: those bars are unread after zone, and the empty
// bar before the cutoff is a reference gap, not a question one.
func TestQuizPageSeparatesUnreadBarsFromStoredGaps(t *testing.T) {
	d := quizAllKinds()
	d.Question.TF = "4h"
	d = revealed(d)
	cut := quizCutoff.Truncate(4 * time.Hour)
	gap := cut.Add(-4 * time.Hour)
	d.Question.Prompt = cut.Format(time.RFC3339) + " 봉"
	src := &quizFutureReadFails{cut: cut, quizBarSource: quizBarSource{gone: func(at time.Time) bool {
		return at.Equal(gap.Add(time.Minute))
	}}}
	reply := quizFilled(t, d, src)
	// 05-20 12:00 to 05-22 00:00 at 4h is nine bars after the cutoff.
	for _, want := range []string{"앞쪽 참고 봉 1개가 저장되어 있지 않습니다.", "문제 시점 뒤 봉 9개를 읽지 못했습니다."} {
		if !strings.Contains(strings.Join(reply.Notes, "\n"), want) {
			t.Errorf("missing notice text %q", want)
		}
	}
	for _, b := range reply.Chart.Bars {
		if b.T >= cut.Unix() && b.S != "unknown" {
			t.Errorf("unread slot exposed as %+v", b)
		}
	}
}

type quizFutureReadFails struct {
	quizBarSource
	cut time.Time
}

func (f *quizFutureReadFails) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	if !q.From.Before(f.cut) {
		return chartapi.Response{}, chartapi.ErrUnavailable
	}
	return f.quizBarSource.Bars(ctx, q)
}

// An anchor older than the first stored bar keeps a slot after the reveal, and
// says nothing about itself before it.
func TestQuizChartSlotsForAnAnchorBeforeTheStoredBars(t *testing.T) {
	d := quizAllKinds()
	listed := quizCutoff.Add(-100 * time.Hour)
	d.Items = d.Items[:1]
	d.Items[0].Evidence = json.RawMessage(`{"anchors":[{"bar_open_at":"` + quizAt(120) + `","price":"100","price_high":"105","kind":"zone"}]}`)
	src := &quizBarSource{gone: func(at time.Time) bool { return at.Before(listed) }}
	if chart := quizSeed(t, d, src); !barTime(chart.Bars[0]).Equal(listed) {
		t.Fatalf("unrevealed chart starts %s, want the first stored bar", barTime(chart.Bars[0]))
	}
	chart := quizSeed(t, revealed(d), src)
	if chart.Bars[0].T != chart.Spots[0].T || chart.Bars[0].S != "unknown" || chart.Cutoff != quizCutoff.Unix() {
		t.Fatalf("revealed chart starts %s, spot at %s, cutoff %d", barTime(chart.Bars[0]), time.Unix(chart.Spots[0].T, 0).UTC(), chart.Cutoff)
	}
}

// A 15m history is many day-long reads of minutes, so some can fail alone.
func TestQuizChartFailedOlderReadKeepsTheNewestBars(t *testing.T) {
	src := &quizOldFails{before: quizCutoff.Add(-100 * time.Hour)}
	detail := quizAllKinds()
	detail.Question.TF = "15m"
	reply := quizFilled(t, detail, src)
	chart := reply.Chart
	if !barTime(chart.Bars[len(chart.Bars)-1]).Equal(quizCutoff.Add(-15*time.Minute)) || !slices.Contains(reply.Notes, "앞쪽 참고 봉 일부를 읽지 못했습니다.") {
		t.Fatalf("chart = %d bars: %q", len(chart.Bars), reply.Notes)
	}
}

type quizOldFails struct {
	quizBarSource
	before time.Time
}

func (f *quizOldFails) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	if q.From.Before(f.before) {
		return chartapi.Response{}, errors.New("slow")
	}
	return f.quizBarSource.Bars(ctx, q)
}

func TestQuizPageFocusUsesPublicWindowAndKeepsEvidencePrivate(t *testing.T) {
	detail := quizAllKinds()
	from := quizCutoff.Add(-525*time.Hour + 15*time.Minute)
	until := from.Add(3 * time.Hour)
	detail.Items[0].Focus = &predictions.QuizFocus{From: from, Until: until, ReferencePrices: []string{"123.4567"}}
	body := quizPageBody(t, detail, &quizBarSource{})
	before := quizSeed(t, detail, &quizBarSource{})
	if len(before.Items) != len(detail.Items) || before.Items[0].Seq != 1 ||
		before.Items[0].Focus == nil || before.Items[1].Focus != nil {
		t.Fatalf("chart items = %+v", before.Items)
	}
	focus := before.Items[0].Focus
	if focus.First != from.Truncate(time.Hour).Unix() ||
		focus.Last != until.Truncate(time.Hour).Unix() || !slices.Equal(focus.Prices, []string{"123.4567"}) {
		t.Fatalf("chart focus = %+v", focus)
	}
	if before.Bars[0].T > focus.First || len(before.Spots) != 0 || len(before.Plans) != 0 {
		t.Fatal("expected public bars and no answer annotations")
	}
	if !strings.Contains(body, `class="quiz-focus-item" data-item="1" aria-pressed="false">1번</button>`) ||
		!strings.Contains(body, `class="quiz-focus-item" data-item="2" aria-pressed="false">2번</button>`) ||
		strings.Contains(body, "quiz-card-label") {
		t.Fatal("expected item controls and no evidence labels")
	}
	revealBody := quizPageBody(t, revealed(detail), &quizBarSource{})
	after := quizSeed(t, revealed(detail), &quizBarSource{})
	if len(after.Spots) == 0 || after.Spots[0].Item != 1 || !strings.Contains(revealBody, "quiz-card-label") {
		t.Fatal("the revealed view must pair the item's chart spots with evidence labels")
	}
}

// The question zone reads the prompt's bar times (hk 9367): each case names the
// bars that are not stored and whether the zone holds any of them. "inside" is an
// empty bar of the question zone, "outside" an empty reference bar, "none" neither.
func TestQuizZoneReadsCitedTimes(t *testing.T) {
	const (
		inside  = "문제 구간에 저장되지 않은 봉이 "
		outside = "앞쪽 참고 봉 "
	)
	kst := func(value string) time.Time {
		at, err := time.ParseInLocation("2006-01-02 15:04", value, kst)
		if err != nil {
			t.Fatal(err)
		}
		return at.UTC()
	}
	// zone names where the empty bars of a chart of n slots from first fall, the
	// bars before cut being the history.
	zone := func(prompt string, cut time.Time, step time.Duration, first time.Time, n int, gone ...time.Time) string {
		slots := make([]jBar, n)
		before := 0
		for i := range slots {
			at := first.Add(time.Duration(i) * step)
			slots[i] = jBar{T: at.Unix(), S: "ok"}
			if slices.ContainsFunc(gone, at.Equal) {
				slots[i].S = "unknown"
			}
			if at.Before(cut) {
				before++
			}
		}
		notes := quizZoneNotes(quizQuestionZones(prompt, nil, cut, step), nil, slots, before)
		switch {
		case slices.ContainsFunc(notes, func(n string) bool { return strings.HasPrefix(n, inside) }):
			return "inside"
		case slices.ContainsFunc(notes, func(n string) bool { return strings.HasPrefix(n, outside) }):
			return "outside"
		}
		return "none"
	}
	check := func(name, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s: zone = %s, want %s", name, got, want)
		}
	}
	const h = time.Hour
	// Shown bars open 05-19 09:00 to 05-20 20:00 KST; the cutoff is 21:00.
	cut, first := kst("2026-05-20 21:00"), kst("2026-05-19 09:00")
	hourly := func(prompt string, gone ...string) string {
		var at []time.Time
		for _, g := range gone {
			at = append(at, kst(g))
		}
		return zone(prompt, cut, h, first, 36, at...)
	}

	check("on-screen format", hourly("2026-05-19 13:00 KST 봉을 보세요.", "2026-05-19 13:00"), "inside")

	// A range is intersected with the chart, so an end at or past it still counts.
	for _, prompt := range []string{
		"2026-05-20 18:00 KST부터 2026-05-20 21:00 KST까지",
		"5월 20일 18:00 KST ~ 5월 20일 21:00 KST",
		"5월 20일 18:00 KST부터 가격이 올라 5월 20일 21:00 KST까지",
		"5월 20일 18:00 KST와 5월 20일 21:00 KST 사이",
		"2026-05-20T09:00Z 봉부터 2026-05-20T12:00Z 봉까지",
	} {
		check("last shown bar, "+prompt, hourly(prompt, "2026-05-20 20:00"), "inside")
	}
	check("range around the chart", hourly("2026-05-01 09:00 KST부터 2026-06-01 09:00 KST까지", "2026-05-20 10:00"), "inside")
	check("range before the chart", hourly("2026-05-01 09:00 KST부터 2026-05-02 09:00 KST까지", "2026-05-20 10:00"), "outside")
	// After the reveal the chart has a slot at the cutoff, which closed after it:
	// that is an after-zone bar, named by its own row.
	check("first bar after the cutoff", zone("5월 20일 18:00 KST부터 5월 20일 21:00 KST까지", cut, h, first, 40, cut), "none")

	// Two bars cited apart are not one range.
	for _, prompt := range []string{
		"5월 19일 13:00 KST 봉과 5월 20일 13:00 KST 봉을 비교하세요.",
		"2026-05-19 13:00 KST에서 돌파한 뒤 2026-05-20 13:00 KST에 되돌렸습니다.",
		"2026-05-19 13:00 KST, 2026-05-20 13:00 KST",
	} {
		check("separate bars, "+prompt, hourly(prompt, "2026-05-19 14:00", "2026-05-20 12:00"), "outside")
		check("separate bar missing, "+prompt, hourly(prompt, "2026-05-20 13:00"), "inside")
	}

	// A yearless time on a chart that crosses a new year.
	cut, first = kst("2027-01-02 09:00"), kst("2026-12-31 09:00")
	check("December before the new year", zone("12월 31일 23:00 KST 봉", cut, h, first, 48, kst("2026-12-31 23:00")), "inside")
	check("range across the new year", zone("12월 31일 22:00 KST부터 1월 1일 02:00 KST까지", cut, h, first, 48, kst("2027-01-01 00:00")), "inside")
	// A daily chart over a year long holds two January firsts.
	daily, old, recent := kst("2025-12-30 09:00"), kst("2026-01-01 09:00"), kst("2027-01-01 09:00")
	check("January is this year's", zone("1월 1일 09:00 KST 봉", cut, 24*h, daily, 368, recent), "inside")
	check("January is not last year's", zone("1월 1일 09:00 KST 봉", cut, 24*h, daily, 368, old), "outside")
}

// The item carries its public range and reference prices, so they are read
// with or without a chart.
func TestQuizPageShowsItemFocusWithoutAChart(t *testing.T) {
	detail := quizAllKinds()
	detail.Items[0].Focus = &predictions.QuizFocus{From: quizCutoff.Add(-5 * time.Hour), Until: quizCutoff,
		ReferencePrices: []string{"1234.5000", "96.5"}}
	const want = "표시된 기간 2026-05-20 16:00 ~ 2026-05-20 21:00 KST · 기준가 1,234.5 / 96.5"
	for name, d := range map[string]predictions.QuizDetail{"unrevealed": detail, "revealed": revealed(detail)} {
		for chart, src := range map[string]chartapi.Source{"no chart": nil, "chart": &quizBarSource{}} {
			body := html.UnescapeString(quizPageBody(t, d, src))
			if strings.Count(body, want) != 1 || strings.Count(body, "quiz-item-focus") != 1 {
				t.Errorf("%s, %s: the focused item alone should read %q", name, chart, want)
			}
		}
	}
}

// quizFailQueries fails every chart read that overlaps [from, to), the way a read
// the chart API could not answer does. A zero range fails nothing.
type quizFailQueries struct {
	quizBarSource
	from, to time.Time
}

func (f *quizFailQueries) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	if q.From.Before(f.to) && q.To.After(f.from) {
		return chartapi.Response{}, chartapi.ErrUnavailable
	}
	return f.quizBarSource.Bars(ctx, q)
}

// quizHours is true for the minutes of the hours that open at the given times,
// so that a 1h bar is missing or no-trade only when all of its minutes are.
func quizHours(opens ...time.Time) func(time.Time) bool { return quizMinutesOf(time.Hour, opens...) }

// quizQuarters is quizHours for 15m bars.
func quizQuarters(opens ...time.Time) func(time.Time) bool {
	return quizMinutesOf(15*time.Minute, opens...)
}

func quizMinutesOf(step time.Duration, opens ...time.Time) func(time.Time) bool {
	return func(at time.Time) bool {
		for _, open := range opens {
			if !at.Before(open) && at.Before(open.Add(step)) {
				return true
			}
		}
		return false
	}
}

// TestQuizChartNotesByZone runs the zone rows of hk 9896 on a 15m question,
// whose bars are folded from minutes a day a request: the 96 bars before the
// cutoff are one request, and the bars after it are read from outcome_until back.
func TestQuizChartNotesByZone(t *testing.T) {
	// at and after count 15m bars from the cutoff.
	at := func(n int) time.Time { return quizCutoff.Add(-time.Duration(n) * 15 * time.Minute) }
	after := func(n int) time.Time { return quizCutoff.Add(time.Duration(n) * 15 * time.Minute) }
	span := func(from, to time.Time) string {
		return from.Format(time.RFC3339) + "부터 " + to.Format(time.RFC3339) + "까지 보세요."
	}
	const (
		unreadOneDay = "문제 구간의 봉 96개를 읽지 못했습니다. 잠시 뒤 다시 열어 주세요."
		refGap       = "앞쪽 참고 봉 1개가 저장되어 있지 않습니다."
		claim        = "문제 구간의 봉은 모두 있습니다."
	)
	dayPrompt := span(at(96), at(1)) // the 96 bars before the cutoff, all of one request
	offChart := span(time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), at(1))

	type zoneCase struct {
		name             string
		prompt           string
		revealed         bool
		gone, noTrade    func(time.Time) bool
		failFrom, failTo time.Time
		focus            *predictions.QuizFocus
		want             []string
	}
	cases := []zoneCase{
		{name: "question zone unread", prompt: dayPrompt, failFrom: at(96), failTo: at(0),
			want: []string{unreadOneDay}},
		{name: "question zone empty", prompt: dayPrompt, gone: quizQuarters(at(10), at(5)),
			want: []string{"문제 구간에 저장되지 않은 봉이 2개 있습니다. 첫 빈 봉 " + quizBarTime(at(10)) + ", 마지막 빈 봉 " + quizBarTime(at(5)) + "."}},
		{name: "reference unread", failFrom: at(288), failTo: at(192),
			want: []string{"앞쪽 참고 봉 일부를 읽지 못했습니다."}},
		{name: "reference empty", gone: quizQuarters(at(200)),
			want: []string{refGap}},
		{name: "after zone unread", revealed: true, failFrom: after(48), failTo: after(144),
			want: []string{"문제 시점 뒤 봉 96개를 읽지 못했습니다."}},
		{name: "after zone unread and empty", revealed: true, failFrom: after(48), failTo: after(144), gone: quizQuarters(after(3)),
			want: []string{"문제 시점 뒤 봉 96개를 읽지 못했습니다.", "문제 시점 뒤 봉 1개가 저장되어 있지 않습니다."}},
		{name: "question unread and reference empty", prompt: dayPrompt, failFrom: at(96), failTo: at(0), gone: quizQuarters(at(200)),
			want: []string{unreadOneDay, refGap}},
		{name: "claim after another row", prompt: dayPrompt, gone: quizQuarters(at(200)),
			want: []string{refGap, claim}},
		{name: "zone partly off the chart, nothing missing", prompt: offChart,
			want: nil},
		{name: "zone partly off the chart, a gap on the chart", prompt: offChart, gone: quizQuarters(at(5)),
			want: []string{"문제 구간에 저장되지 않은 봉이 1개 있습니다. 봉 시작 " + quizBarTime(at(5)) + "."}},
		{name: "zone wholly off the chart", prompt: span(time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)),
			gone: quizQuarters(at(200)), want: []string{refGap}},
		{name: "focus zone clipped to the cutoff", revealed: true, gone: quizQuarters(at(2)),
			focus: &predictions.QuizFocus{From: at(3), Until: after(5)},
			want:  []string{"문제 구간에 저장되지 않은 봉이 1개 있습니다. 봉 시작 " + quizBarTime(at(2)) + "."}},
		{name: "no-trade bars are neither unread nor empty", prompt: dayPrompt, noTrade: quizQuarters(at(10), at(5)),
			want: nil},
		{name: "unread front history cut from the chart", failFrom: at(520), failTo: at(480),
			want: []string{"앞쪽 참고 봉 일부를 읽지 못했습니다."}},
		// A read older than the history cap is never made, so it leaves no note.
		{name: "failed read the page does not make", failFrom: at(600), failTo: at(580),
			want: nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := quizAllKinds()
			d.Question.TF, d.Question.Prompt = "15m", "문제 본문입니다"
			if c.prompt != "" {
				d.Question.Prompt = c.prompt
			}
			if c.focus != nil {
				d.Items[0].Focus = c.focus
			}
			if c.revealed {
				d = revealed(d)
			}
			src := &quizFailQueries{quizBarSource: quizBarSource{gone: c.gone, noTrade: c.noTrade}, from: c.failFrom, to: c.failTo}
			if got := quizFilled(t, d, src).Notes; !slices.Equal(got, c.want) {
				t.Errorf("notes = %q, want %q", got, c.want)
			}
		})
	}
}

// quizFailSpans fails every chart read that overlaps one of the spans, as
// quizFailQueries does for one span.
type quizFailSpans struct {
	quizBarSource
	spans [][2]time.Time
}

func (f *quizFailSpans) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	for _, s := range f.spans {
		if q.From.Before(s[1]) && q.To.After(s[0]) {
			return chartapi.Response{}, chartapi.ErrUnavailable
		}
	}
	return f.quizBarSource.Bars(ctx, q)
}

// TestQuizChartNotesTrimmedUnreadByZone runs a 15m question with its 520-bar
// history. Reads are 96 bars each, so the oldest read, from 520 back to 480 bars
// before the cutoff, is the chart's trimmed front: its 40 bars are unread and cut
// from the chart. A trimmed unread bar counts in the question zone when a cited
// window covers it, and in the reference zone otherwise (hk 9901).
func TestQuizChartNotesTrimmedUnreadByZone(t *testing.T) {
	at := func(n int) time.Time { return quizCutoff.Add(-time.Duration(n) * 15 * time.Minute) }
	span := func(from, to time.Time) string {
		return from.Format(time.RFC3339) + "부터 " + to.Format(time.RFC3339) + "까지 보세요."
	}
	trimmed := [2]time.Time{at(520), at(480)}
	const refUnread = "앞쪽 참고 봉 일부를 읽지 못했습니다."

	cases := []struct {
		name   string
		prompt string // empty keeps the question's own prompt, which cites no time
		fails  [][2]time.Time
		want   []string
	}{
		{name: "cited range covers the trimmed bars", prompt: span(at(520), at(481)),
			fails: [][2]time.Time{trimmed},
			want:  []string{"문제 구간의 봉 40개를 읽지 못했습니다. 잠시 뒤 다시 열어 주세요."}},
		// The read from 192 back to 96 bars fails too: 96 drawn unread bars join the 40.
		{name: "cited range covers trimmed and drawn unread bars", prompt: span(at(520), at(96)),
			fails: [][2]time.Time{trimmed, {at(192), at(96)}},
			want:  []string{"문제 구간의 봉 136개를 읽지 못했습니다. 잠시 뒤 다시 열어 주세요."}},
		{name: "cited time in the trimmed bars, the rest reference", prompt: at(510).Format(time.RFC3339) + "을 보세요.",
			fails: [][2]time.Time{trimmed},
			want:  []string{"문제 구간의 봉 1개를 읽지 못했습니다. 잠시 뒤 다시 열어 주세요.", refUnread}},
		{name: "no cited time, reference as today", fails: [][2]time.Time{trimmed},
			want: []string{refUnread}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := quizAllKinds()
			d.Question.TF = "15m"
			if c.prompt != "" {
				d.Question.Prompt = c.prompt
			}
			src := &quizFailSpans{spans: c.fails}
			if got := quizFilled(t, d, src).Notes; !slices.Equal(got, c.want) {
				t.Errorf("notes = %q, want %q", got, c.want)
			}
		})
	}
}

// Hidden evidence does not reach the notes before the reveal: the same bars read
// the same, whether an anchor points at a missing bar or not.
func TestQuizPageNotesDoNotReadHiddenEvidence(t *testing.T) {
	gap := quizCutoff.Add(-6 * time.Hour) // item 7's evidence anchor, in quizAllKinds
	src := func() *quizBarSource { return &quizBarSource{gone: quizHours(gap)} }
	pointed := quizAllKinds()
	elsewhere := quizAllKinds()
	for i := range elsewhere.Items {
		elsewhere.Items[i].Evidence = json.RawMessage(`{"anchors":[{"bar_open_at":"` + quizAt(2) + `","kind":"bar"}]}`)
	}
	chart := quizChartBody(t, pointed, src())
	if second := quizChartBody(t, elsewhere, src()); second != chart {
		t.Error("the unrevealed chart depends on the hidden evidence")
	}
	if quizPageBody(t, pointed, src()) != quizPageBody(t, elsewhere, src()) {
		t.Error("the unrevealed page depends on the hidden evidence")
	}
	if got := quizFilled(t, pointed, src()).Notes; !slices.Equal(got, []string{"앞쪽 참고 봉 1개가 저장되어 있지 않습니다."}) {
		t.Errorf("notes = %q", got)
	}
}

func TestQuizPageRequestWindows(t *testing.T) {
	// Direct bars come up to 1000 a request, minutes a day a request.
	for _, tc := range []struct {
		name, tf      string
		reveal, focus bool
		history       time.Duration
		interval      chartapi.Interval
		span          time.Duration
	}{
		{"unrevealed", "1h", false, false, 520 * time.Hour, chartapi.Interval1h, 1000 * time.Hour},
		{"revealed", "1h", true, false, 720 * time.Hour, chartapi.Interval1h, 1000 * time.Hour},
		{"focused", "1h", false, true, 620 * time.Hour, chartapi.Interval1h, 1000 * time.Hour},
		{"12h", "12h", false, false, 187 * 12 * time.Hour, chartapi.Interval4h, 4000 * time.Hour},
		{"15m unrevealed", "15m", false, false, 520 * 15 * time.Minute, chartapi.Interval1m, 24 * time.Hour},
		{"15m revealed", "15m", true, false, 1500 * 15 * time.Minute, chartapi.Interval1m, 24 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detail := quizAllKinds()
			detail.Question.TF = tc.tf
			detail.Items[0].Evidence = json.RawMessage(`{"anchors":[{"bar_open_at":"` + quizAt(700) + `","price":"95"}]}`)
			if tc.focus {
				detail.Items[0].Focus = &predictions.QuizFocus{From: quizCutoff.Add(-600 * time.Hour), Until: quizCutoff}
			}
			if tc.reveal {
				detail = revealed(detail)
			}
			src := &quizBarSource{}
			quizFilled(t, detail, src)
			want := map[chartapi.Query]bool{}
			add := func(from, until time.Time) {
				for hi := until; hi.After(from); {
					lo := hi.Add(-tc.span)
					if lo.Before(from) {
						lo = from
					}
					want[chartapi.Query{Market: "crypto", Venue: "upbit", Symbol: "KRW-BTC", Interval: tc.interval, From: lo, To: hi}] = true
					hi = lo
				}
			}
			add(quizCutoff.Add(-tc.history), quizCutoff)
			if tc.reveal {
				add(quizCutoff, quizUntil)
			}
			for _, q := range src.queries {
				if !want[q] {
					t.Errorf("unexpected or repeated request: %+v", q)
				}
				delete(want, q)
			}
			if len(want) != 0 {
				t.Errorf("missing %d requests", len(want))
			}
		})
	}
}

func TestQuizChartRangeRevealAndLimits(t *testing.T) {
	detail := quizAllKinds()
	detail.Items[0].Evidence = json.RawMessage(`{"anchors":[{"bar_open_at":"` + quizAt(700) + `","price":"95"}]}`)
	detail.Question.OutcomeUntil = quizCutoff.Add(1600 * time.Hour)
	for _, tc := range []struct {
		name           string
		detail         predictions.QuizDetail
		now            time.Time
		history, after time.Duration
	}{
		{"blind", detail, quizCutoff.Add(1700 * time.Hour), 520 * time.Hour, 0},
		{"revealed/capped", revealed(detail), quizCutoff.Add(1700 * time.Hour), 720 * time.Hour, 1500 * time.Hour},
		{"revealed/now", revealed(detail), quizCutoff.Add(26*time.Hour + time.Minute), 720 * time.Hour, 26 * time.Hour},
		{"revealed/outcome", revealed(quizAllKinds()), quizCutoff.Add(72 * time.Hour), 520 * time.Hour, 36 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := tc.detail.View()
			// Even if the caller passes private evidence, an unrevealed range must ignore it.
			view.Items[0].Evidence = tc.detail.Items[0].Evidence
			r, ok := QuizChartRangeFor(view, tc.now)
			if !ok || r.From != quizCutoff.Add(-tc.history) || r.Cutoff != quizCutoff || r.Until != quizCutoff.Add(tc.after) {
				t.Fatalf("range = %+v, %v", r, ok)
			}
		})
	}
}

func TestQuizChartRangeTwelveHoursUsesFourHourSource(t *testing.T) {
	detail := quizAllKinds()
	detail.Question.TF = "12h"
	r, ok := QuizChartRangeFor(detail.View(), quizUntil)
	if !ok || r.SourceStep != 4*time.Hour {
		t.Fatalf("12h range = %+v, %v", r, ok)
	}
}

func TestQuizSpotsPriceHighDefinesZone(t *testing.T) {
	for _, tc := range []struct{ kind, fallback string }{
		{"level", "line"}, {"entry", "line"}, {"", "bar"},
	} {
		t.Run(tc.fallback+"_"+tc.kind, func(t *testing.T) {
			items := []predictions.QuizItemView{{Seq: 1, Evidence: json.RawMessage(fmt.Sprintf(
				`{"anchors":[{"kind":%q,"price":"95","price_high":"105"},{"kind":%q,"price":"95"}]}`, tc.kind, tc.kind))}}
			spots := quizSpots(items, time.Hour)
			if len(spots) != 2 || spots[0].Shape != "zone" || spots[0].Price != "95" || spots[0].High != "105" ||
				spots[1].Shape != tc.fallback || spots[1].Price != "95" || spots[1].High != "" {
				t.Fatalf("spots = %+v", spots)
			}
		})
	}
}

func TestQuizPagePromisesFirstHitOnlyWhenRevealReadsBars(t *testing.T) {
	const promise = "공개 때 저장 봉으로 판정합니다."
	for _, tc := range []struct {
		name, mode string
		window     time.Duration
		want       bool
	}{
		{"resolved", predictions.QuizResolved, 2 * time.Hour, true},
		{"zero whole bars", predictions.QuizResolved, 0, false},
		{"live", predictions.QuizLive, 2 * time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detail := quizAllKinds()
			detail.Question.Mode = tc.mode
			detail.Question.OutcomeUntil = quizCutoff.Add(tc.window)
			body := quizPageBody(t, detail, nil)
			if strings.Contains(body, promise) != tc.want {
				t.Errorf("page shows the reveal promise = %v, want %v", !tc.want, tc.want)
			}
		})
	}
}

type quizHistoryExhaustsBudget struct {
	source chartapi.Source
	cancel context.CancelFunc
}

func (f quizHistoryExhaustsBudget) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	if q.From.Before(quizCutoff) {
		// End the request's shared budget as soon as the history begins.
		f.cancel()
		<-ctx.Done()
	}
	if err := ctx.Err(); err != nil {
		return chartapi.Response{}, err
	}
	return f.source.Bars(ctx, q)
}

func TestQuizChartKeepsOutcomeWhenHistoryExhaustsBudget(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := server{quizBars: quizHistoryExhaustsBudget{source: &quizBarSource{}, cancel: cancel}}
	view := revealed(quizAllKinds()).View()
	reply := s.quizChartFor(ctx, view, quizUntil, true)
	chart, notes := reply.Chart, reply.Notes
	if chart == nil || chart.Cutoff != quizCutoff.Unix() {
		t.Fatalf("missing outcome chart: %v", notes)
	}
	count := 0
	for _, bar := range chart.Bars {
		if bar.T < chart.Cutoff {
			continue
		}
		if bar.S != "ok" {
			t.Fatalf("outcome bar = %+v", bar)
		}
		count++
	}
	if want := int(quizUntil.Sub(quizCutoff) / time.Hour); count != want {
		t.Fatalf("got %d outcome bars, want %d", count, want)
	}
}

func TestQuizPageShowsEvidenceBeforeHistoryCap(t *testing.T) {
	detail := revealed(quizAllKinds())
	cutoff := quizCutoff.Truncate(24 * time.Hour)
	detail.Question.TF = "1d"
	detail.Question.CutoffAt, detail.Question.OutcomeUntil = cutoff, cutoff
	first := cutoff.Add(-quizMaxHistory * 24 * time.Hour)
	old := first.Add(-24 * time.Hour)
	detail.Items[0].Evidence = json.RawMessage(`{"anchors":[{"bar_open_at":"` + old.Format(time.RFC3339) + `","label":"오래된 근거"}]}`)
	src := &quizBarSource{}
	reply := quizFilled(t, detail, src)
	chart := *reply.Chart
	if len(chart.Spots) == 0 || chart.Spots[0].N != 1 || chart.Spots[0].T != old.Unix() {
		t.Fatalf("old anchor lost its time or number: %+v", chart.Spots)
	}
	if body := quizPageBody(t, detail, src); !strings.Contains(body, `data-spot="1"`) || !slices.Contains(reply.Notes, "차트 범위보다 앞선 근거입니다") {
		t.Error("old anchor lacks its numbered card or chart notice")
	}
	for _, query := range src.queries {
		if query.From.Before(first) {
			t.Errorf("read before the history cap: %v", query.From)
		}
	}
}

type quizOutcomeExhaustsBudget struct {
	chartapi.Source
	cutoff time.Time
}

func (f quizOutcomeExhaustsBudget) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	if !q.From.Before(f.cutoff) {
		<-ctx.Done()
	}
	if err := ctx.Err(); err != nil {
		return chartapi.Response{}, err
	}
	return f.Source.Bars(ctx, q)
}

func TestQuizChartKeepsHistoryWhenOutcomeTimesOut(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	detail := revealed(quizAllKinds())
	cutoff := quizCutoff.Truncate(24 * time.Hour)
	detail.Question.TF, detail.Question.CutoffAt = "1d", cutoff
	detail.Question.OutcomeUntil = cutoff.Add(24 * time.Hour)
	src := quizOutcomeExhaustsBudget{Source: &quizBarSource{}, cutoff: cutoff}
	reply := (server{quizBars: src}).quizChartFor(ctx, detail.View(), detail.Question.OutcomeUntil, true)
	chart, notes := reply.Chart, reply.Notes
	if chart == nil || !slices.ContainsFunc(chart.Bars, func(bar jBar) bool {
		return bar.T == cutoff.Add(-24*time.Hour).Unix() && bar.S == "ok"
	}) {
		t.Fatalf("the latest history bar disappeared after the outcome read timed out: %v", notes)
	}
}

// TestQuizChartSolvableBeforeTheFirstBar: the two confirmed no-trade slots left
// of the first traded bar count as known, though the chart does not draw them.
// The same slots uncollected do not (hk 10411).
func TestQuizChartSolvableBeforeTheFirstBar(t *testing.T) {
	first := quizCutoff.Add(-100 * time.Hour)
	before := func(at time.Time) bool { return at.Before(first) }
	two := func(at time.Time) bool { return before(at) && !at.Before(first.Add(-2*time.Hour)) }
	detail := quizAllKinds()
	detail.Question.Prompt = first.Format(time.RFC3339) + " 봉을 보세요."
	read := func(src *quizBarSource) quizChartReply {
		return (server{quizBars: src}).quizChartFor(context.Background(), detail.View(), detail.Question.OutcomeUntil, false)
	}
	noTrade := read(&quizBarSource{noTrade: two, gone: func(at time.Time) bool { return before(at) && !two(at) }})
	unknown := read(&quizBarSource{gone: before})
	if noTrade.Chart == nil || unknown.Chart == nil || noTrade.Chart.Bars[0].T != first.Unix() {
		t.Fatalf("charts = %+v, %+v: want both to start at the first traded bar", noTrade.Chart, unknown.Chart)
	}
	if !slices.Equal(noTrade.Chart.Bars, unknown.Chart.Bars) {
		t.Fatal("the drawn bars differ")
	}
	if noTrade.Solvable == nil || !*noTrade.Solvable {
		t.Error("confirmed no-trade slots before the first bar must be solvable")
	}
	if unknown.Solvable == nil || *unknown.Solvable {
		t.Error("unknown slots before the first bar must not be solvable")
	}
}

func TestQuizChartSolvable(t *testing.T) {
	const step = time.Hour
	at := func(i int) time.Time { return quizCutoff.Add(time.Duration(i-10) * step) }
	zone := func(first, last int) quizCitedWindow { return quizCitedWindow{at(first), at(last)} }
	for _, tc := range []struct {
		name   string
		zones  []quizCitedWindow
		slot   int
		status string
		want   bool
	}{
		{"complete", []quizCitedWindow{zone(3, 5)}, 0, "ok", true},
		{"unread", []quizCitedWindow{zone(3, 5)}, 4, "unread", false},
		{"unknown", []quizCitedWindow{zone(3, 5)}, 4, "unknown", false},
		{"missing left margin", []quizCitedWindow{zone(3, 5)}, 1, "unknown", false},
		{"missing right margin", []quizCitedWindow{zone(3, 5)}, 7, "unknown", false},
		{"no trade", []quizCitedWindow{zone(3, 5)}, 4, "no_trade", true},
		{"ends at cutoff", []quizCitedWindow{zone(8, 9)}, 0, "ok", true},
		{"left margin off chart", []quizCitedWindow{zone(1, 2)}, 0, "ok", false},
		{"zone starts off chart", []quizCitedWindow{zone(-1, 2)}, 0, "ok", false},
		{"second zone incomplete", []quizCitedWindow{zone(2, 3), zone(7, 8)}, 8, "unknown", false},
		{"no zone", nil, 0, "ok", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history := make([]jBar, 10)
			for i := range history {
				history[i] = jBar{T: at(i).Unix(), S: "ok"}
			}
			history[tc.slot].S = tc.status
			if got := quizSolvable(tc.zones, history, quizCutoff, step); got != tc.want {
				t.Fatalf("solvable = %v, want %v", got, tc.want)
			}
		})
	}
	detail := quizAllKinds()
	reply := quizFilled(t, detail, &quizBarSource{})
	if reply.Chart == nil || reply.HasZone || reply.Solvable == nil || *reply.Solvable {
		t.Fatal("a chart with no question zone must not be solvable")
	}
	detail.Question.Prompt = at(9).Format(time.RFC3339) + " 봉을 보세요."
	reply = quizFilled(t, detail, &quizBarSource{})
	if reply.Chart == nil || !reply.HasZone || reply.Solvable == nil || !*reply.Solvable {
		t.Fatal("a complete zone at the cutoff must be solvable")
	}
	reply = quizFilled(t, detail, &quizBarSource{gone: func(time.Time) bool { return true }})
	if reply.Chart != nil || reply.Solvable != nil {
		t.Fatal("a chartless reply must not be solvable")
	}
}

func TestQuizStockDailyChart(t *testing.T) {
	for _, tc := range []struct {
		symbol, market, venue string
		hour, minute          int
	}{
		{"KRX:005930", "kr", "KRX", 0, 0},
		{"NASDAQ:AAPL", "us", "NASD", 14, 30},
	} {
		t.Run(tc.symbol, func(t *testing.T) {
			fri := time.Date(2026, 12, 18, tc.hour, tc.minute, 0, 0, time.UTC)
			mon := fri.AddDate(0, 0, 3)
			tue := mon.AddDate(0, 0, 1)
			closeAt := func(at time.Time) time.Time { return at.Add(6*time.Hour + 30*time.Minute) }
			stock := testChartSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
				if q.Market != tc.market || q.TF != "1d" {
					t.Fatalf("route %+v", q)
				}
				var result chartseries.Result
				add := func(at time.Time, venue string, complete bool) {
					result.Bars = append(result.Bars, chartseries.Bar{Row: chartseries.Row{At: at, Venue: venue, Open: "100", High: "110", Low: "90", Close: "105"}, End: closeAt(at), Complete: complete})
				}
				add(fri.AddDate(0, 0, -1), tc.venue, false)
				add(fri, tc.venue, true)
				add(mon, "OTHER", true)
				add(mon, tc.venue, true)
				add(tue, tc.venue, true)
				add(tue.AddDate(0, 0, 1), tc.venue, true)
				return result, nil
			})
			d := quizAllKinds()
			d.Question.Symbol, d.Question.TF = tc.symbol, "1d"
			d.Question.CutoffAt = mon.Add(time.Hour)
			d.Question.OutcomeUntil = closeAt(tue).Add(-time.Second)
			d.Question.Prompt = "2026-12-20T00:00Z"
			d.Question.SourceRef = new("secret-source")
			d.Items[0].AnswerKey = json.RawMessage(`{"concept":"order_block","anchors":[{"bar_open_at":"` + fri.Format(time.RFC3339) + `","price":"100"}]}`)
			d.Items[0].Evidence = json.RawMessage(`{"anchors":[{"bar_open_at":"` + fri.Format(time.RFC3339) + `","price":"100"}]}`)
			d.Items[0].Focus = &predictions.QuizFocus{From: fri.AddDate(0, 0, 1), Until: tue}
			d.Items[1].Focus = &predictions.QuizFocus{From: fri.AddDate(0, 0, 1), Until: mon}
			if label := quizOpenLabel(d.View(), fri); label != "2026-12-18" {
				t.Fatalf("date %s", label)
			}
			get := func(detail predictions.QuizDetail, flag string) *quizChart {
				h, err := New(&fixture{}, WithQuiz(quizPageFixture{detail: detail}), WithChart(chartseries.Readers{API: &quizBarSource{}, Stored: stock}))
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest("GET", "/quiz/9/chart?fill=1&revealed="+flag, nil)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req.WithContext(auth.WithIdentity(req.Context(), quizOperator)))
				body := w.Body.String()
				if flag == "0" {
					for _, private := range []string{"concept", "key", "evidence", "anchors", "source_ref", "secret", strconv.FormatInt(mon.Unix(), 10)} {
						if strings.Contains(body, private) {
							t.Fatalf("leak %s: %s", private, body)
						}
					}
				}
				var reply quizChartReply
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Chart == nil || reply.Chart.Market != tc.market ||
					reply.Missing || reply.MissingBars != 0 || reply.HasZone || reply.Solvable != nil || reply.Wait || reply.Gained {
					t.Fatalf("response %d %s", w.Code, body)
				}
				return reply.Chart
			}
			pre := get(d, "0")
			if len(pre.Bars) != 1 || pre.Bars[0].T != fri.Unix() || pre.Items[0].Focus != nil || pre.Cutoff != 0 {
				t.Fatalf("before %+v", pre)
			}
			d.Answers = []predictions.QuizAnswerRow{{ID: 1, ItemSeq: 3, Answer: json.RawMessage(`{"entry":"103","stop":"96","tp1":"123"}`)}}
			pending := server{chart: stock}.quizStockChart(context.Background(), revealed(d).View(), mon)
			if pending.Chart == nil || len(pending.Chart.Bars) != 1 || len(pending.Chart.Plans) != 0 || len(pending.Chart.Mine) != 0 ||
				!slices.Contains(pending.Notes, "문제 시점 뒤 저장 봉이 아직 없습니다.") {
				t.Errorf("pending chart %+v notes %v", pending.Chart, pending.Notes)
			}
			post := get(revealed(d), "1")
			if len(post.Bars) != 2 || post.Bars[0].T != fri.Unix() || post.Bars[1].T != mon.Unix() ||
				post.Cutoff != mon.Unix() || len(post.Spots) == 0 || post.Spots[0].T != fri.Unix() ||
				len(post.Plans) != 1 || post.Plans[0].From != mon.Unix() ||
				len(post.Mine) != 1 || post.Mine[0].From != mon.Unix() {
				t.Fatalf("after %+v", post)
			}
			if f := post.Items[0].Focus; f == nil || f.First != mon.Unix() || f.Last != mon.Unix() || post.Items[1].Focus != nil {
				t.Fatalf("focus %+v", post.Items)
			}
			d.Question.CutoffAt = closeAt(fri)
			if got := get(d, "0"); len(got.Bars) != 1 || got.Bars[0].T != fri.Unix() {
				t.Fatalf("exact close %+v", got)
			}
		})
	}
}

func TestQuizStockReadNotes(t *testing.T) {
	view := quizAllKinds().View()
	view.Symbol, view.TF = "KRX:005930", "1d"
	for _, tc := range []struct {
		name string
		src  chartseries.Source
		want string
	}{
		{"off", nil, quizChartNoSource},
		{"api only", chartseries.Readers{API: &quizBarSource{}}, quizChartNoSource},
		{"failed", testChartSource(func(context.Context, chartseries.Request) (chartseries.Result, error) {
			return chartseries.Result{}, errors.New("read")
		}), quizChartUnread},
		{"stored unavailable", testChartSource(func(context.Context, chartseries.Request) (chartseries.Result, error) {
			return chartseries.Result{Reasons: []string{"stored_unavailable"}}, nil
		}), quizChartUnread},
		{"empty", testChartSource(func(context.Context, chartseries.Request) (chartseries.Result, error) {
			return chartseries.Result{}, nil
		}), quizChartEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := server{chart: tc.src, quizBars: &quizBarSource{}}
			got := s.quizChartFor(context.Background(), view, quizUntil, true)
			if got.Chart != nil || !slices.Equal(got.Notes, []string{tc.want}) || got.Missing || got.MissingBars != 0 {
				t.Fatalf("%+v", got)
			}
			if r := s.quizLayersFor(context.Background(), view.Symbol, view.TF, view.CutoffAt, quizUntil); r.Reason != quizLayersUnsupported {
				t.Fatalf("layers %+v", r)
			}
		})
	}
}

func TestQuizStockHistoryAndOutcome(t *testing.T) {
	cut := time.Date(2018, 10, 29, 13, 30, 0, 0, time.UTC)
	d := quizAllKinds()
	d.Question.Symbol, d.Question.TF = "NYSE:IBM", "1d"
	d.Question.CutoffAt = cut
	d.Question.OutcomeUntil = cut.AddDate(9, 0, 0)
	d.Items = d.Items[:1]
	at := func(i int) time.Time { return cut.AddDate(0, 0, 2*i) }
	d.Items[0].Evidence = json.RawMessage(`{"anchors":[{"bar_open_at":"` + at(-200).Format(time.RFC3339) + `"}]}`)
	d.Items[0].AnswerKey = json.RawMessage(`{"anchors":[]}`)
	s := server{chart: testChartSource(func(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
		if q.From.Before(cut.AddDate(0, 0, -1500)) {
			t.Fatal("read past history limit")
		}
		var out chartseries.Result
		for i := -800; i < 1600; i++ {
			open := at(i)
			if !open.Before(q.From) && open.Before(q.Until) {
				out.Bars = append(out.Bars, chartseries.Bar{Row: chartseries.Row{Venue: "NYSE", At: open}, End: open.Add(6 * time.Hour), Complete: true})
			}
		}
		return out, nil
	})}
	check := func(d predictions.QuizDetail, now time.Time, first, after int) {
		t.Helper()
		r := s.quizChartFor(context.Background(), d.View(), now, false)
		if r.Chart == nil || len(r.Chart.Bars) != after-first || r.Chart.Bars[0].T != at(first).Unix() || r.Chart.Bars[len(r.Chart.Bars)-1].T != at(after-1).Unix() {
			t.Fatalf("history %d outcome %d: %+v", first, after, r.Notes)
		}
	}
	check(d, cut, -120, 0)
	d.Items[0].Focus = &predictions.QuizFocus{From: at(-150), Until: cut}
	check(d, cut, -170, 0)
	check(revealed(d), at(5), -220, 5)
	check(revealed(d), d.Question.OutcomeUntil, -220, 1500)
}
