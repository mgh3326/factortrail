package board

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// quizBarSource is a synthetic chart API: every asked minute or day is a
// confirmed bar unless gone says it is not collected.
type quizBarSource struct {
	mu      sync.Mutex
	queries []chartapi.Query
	gone    func(time.Time) bool
	err     error
}

func (f *quizBarSource) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	f.mu.Lock()
	f.queries = append(f.queries, q)
	f.mu.Unlock()
	if f.err != nil {
		return chartapi.Response{}, f.err
	}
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

var quizSeedRE = regexp.MustCompile(`(?s)<div class="quiz-chart-data" hidden>(.*?)</div>`)

func quizSeed(t *testing.T, body string) quizChart {
	t.Helper()
	match := quizSeedRE.FindStringSubmatch(body)
	if match == nil {
		t.Fatalf("no chart seed in %s", body)
	}
	var out quizChart
	if err := json.Unmarshal([]byte(html.UnescapeString(match[1])), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func barTime(b jBar) time.Time { return time.Unix(b.T, 0).UTC() }

func TestQuizChartStopsAtTheCutoffBeforeTheReveal(t *testing.T) {
	src := &quizBarSource{}
	chart := quizSeed(t, quizPageBody(t, quizAllKinds(), src))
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
	if q := src.queries[0]; q.Market != "crypto" || q.Venue != "upbit" || q.Symbol != "KRW-BTC" || q.Interval != chartapi.Interval1m {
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
		chart := quizSeed(t, quizPageBody(t, d, &quizBarSource{}))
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
	chart := quizSeed(t, quizPageBody(t, quizAllKinds(), src))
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
// page before the reveal, and the page asks no other endpoint for data.
func TestQuizPageBeforeRevealHoldsNothingFromTheKeys(t *testing.T) {
	body := quizPageBody(t, quizAllKinds(), &quizBarSource{})
	// The page's own content: the site menu names some concepts itself.
	_, main, ok := strings.Cut(body, "<main>")
	if !ok {
		t.Fatal("no main")
	}
	for _, secret := range []string{
		"secret", "111.111", "92.222", "order_block", "support_resistance", "risk_reward", "fakeout", "trendline", "custom_idea",
		"오더블록", "지지와 저항", "손익비", "거짓 돌파", "answer_key", "anchors", "price_high", "quiz-card", `"spots"`, `"plans"`, "cutoff_t",
		"정답", "근거",
	} {
		if strings.Contains(main, secret) || strings.Contains(html.UnescapeString(main), secret) {
			t.Errorf("unrevealed page holds %q", secret)
		}
	}
	// The bars are in the page itself: there is no data endpoint to ask.
	if strings.Contains(body, "data-data-url") || strings.Contains(body, "hx-get") {
		t.Error("unrevealed page asks another endpoint for data")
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

	// The what-if panel's candidates (hk 9320) are read from the bars alone:
	// declared prices are shown as question text but do not become candidates.
	body = quizPageBody(t, quizAllKinds(), quizShapeSource())
	panels := quizPanels(t, body)
	if len(panels) != 1 || len(panels[0].Levels) == 0 || panels[0].Stop != "" || panels[0].TP1 != "" {
		t.Fatalf("unrevealed panels = %+v", panels)
	}
	for _, l := range panels[0].Levels {
		if l.Spot || strings.Contains(l.Name, "secret") || slices.Contains([]string{"111.111", "92.222", "101.5", "103", "97", "120", "119"}, l.Price) {
			t.Errorf("unrevealed candidate %+v", l)
		}
	}
	for _, secret := range []string{"secret", "111.111", "92.222", "근거", "정답"} {
		if strings.Contains(html.UnescapeString(body), secret) {
			t.Errorf("unrevealed panel page holds %q", secret)
		}
	}
	if second := quizPageBody(t, other, quizShapeSource()); second != body {
		t.Error("the unrevealed panel depends on the answer keys or evidence")
	}
}

func TestQuizPageAfterRevealDrawsOutcomeSpotsAndPlan(t *testing.T) {
	src := &quizBarSource{}
	body := quizPageBody(t, revealed(quizAllKinds()), src)
	chart := quizSeed(t, body)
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
		{"오더블록", "secret 매수 박스", "secret 첫째 설명"},
		{"지지와 저항", "secret 지지선", "secret 둘째 설명"},
		{"손익비", "secret 진입", "secret 셋째 설명"},
		{"손익비", "secret 손절", "secret 셋째 설명"},
		{"손익비", "secret 목표", "secret 셋째 설명"},
		{"거짓 돌파", "secret 꼬리", "secret 넷째 설명"},
		{"거짓 돌파", "secret 봉", "secret 넷째 설명"},
		{"추세선", "근거 봉 2026-05-20 13:00 KST", "secret 다섯째 설명"},
		{"custom_idea", "근거 봉 2026-05-20 14:00 KST"},
		{"트랩(함정)", "근거 봉 2026-05-20 15:00 KST", "secret 일곱째 설명"},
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
		"outcome":  rows("방향", "하락", "판정 가격", "진입 101.5 · 손절 103 · 목표 97", "먼저 닿는 곳", "공개 때 저장 봉으로 판정합니다."),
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
	body := quizPageBody(t, d, src)
	chart := quizSeed(t, body)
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
	if !strings.Contains(body, "저장 봉 1개가 비어 있습니다.") {
		t.Error("the missing bar is not reported")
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
		if !strings.Contains(body, "문제 본문입니다") || !strings.Contains(body, c.note) {
			t.Errorf("%s: page lacks the prompt or %q: %s", name, c.note, body)
		}
		if strings.Contains(body, "quiz-chart-canvas") || strings.Contains(body, "quiz-chart.js") {
			t.Errorf("%s: page draws a chart", name)
		}
		if c.detail.RevealedAt != nil && (!strings.Contains(body, `data-spot="10"`) || !strings.Contains(body, "손익비(R)")) {
			t.Errorf("%s: the revealed text is gone", name)
		}
	}
	// Some bars missing: the chart is drawn and the page says so.
	gap := quizCutoff.Add(-5 * time.Hour)
	body := quizPageBody(t, quizAllKinds(), &quizBarSource{gone: func(at time.Time) bool { return at.Truncate(time.Hour).Equal(gap) }})
	if !strings.Contains(body, "저장 봉 1개가 비어 있습니다.") || quizSeed(t, body).Bars[515].S != "unknown" {
		t.Errorf("a missing bar is not shown as a gap: %s", body)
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
		name, prompt, overlap string
	}{
		{"inside", first.Add(-step).In(quizZone).Format("1월 2일 15:04") + " KST부터 " +
			first.Add(step).Format("2006-01-02T15:04Z07:00") + " 봉까지", "문제에 명시된 봉 구간에 빈 봉이 있습니다."},
		{"outside", cut.Add(-step).Format(time.RFC3339) + " 봉", "문제에 명시된 봉 구간에는 빈 봉이 없습니다."},
		{"uncited", "차트를 보세요.", "차트에 표시된 구간에 해당하는 봉 시각이 문제에 명시되어 있지 않습니다."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := quizAllKinds()
			d.Question.TF, d.Question.Prompt = "4h", tc.prompt
			body := quizPageBody(t, d, src)
			for _, want := range []string{"저장 봉 2개가 비어 있습니다.", quizBarTime(first), quizBarTime(last), tc.overlap} {
				if !strings.Contains(body, want) {
					t.Errorf("missing notice text %q", want)
				}
			}
		})
	}
}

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
	body := quizPageBody(t, d, src)
	for _, want := range []string{"저장 봉 1개가 비어 있습니다.", "봉 시작 " + quizBarTime(gap),
		"문제에 명시된 봉 구간의 일부를 읽지 못해 빈 봉 여부를 확인할 수 없습니다.", "일부 저장 봉을 읽지 못했습니다."} {
		if !strings.Contains(body, want) {
			t.Errorf("missing notice text %q", want)
		}
	}
	for _, b := range quizSeed(t, body).Bars {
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
	if chart := quizSeed(t, quizPageBody(t, d, src)); !barTime(chart.Bars[0]).Equal(listed) {
		t.Fatalf("unrevealed chart starts %s, want the first stored bar", barTime(chart.Bars[0]))
	}
	chart := quizSeed(t, quizPageBody(t, revealed(d), src))
	if chart.Bars[0].T != chart.Spots[0].T || chart.Bars[0].S != "unknown" || chart.Cutoff != quizCutoff.Unix() {
		t.Fatalf("revealed chart starts %s, spot at %s, cutoff %d", barTime(chart.Bars[0]), time.Unix(chart.Spots[0].T, 0).UTC(), chart.Cutoff)
	}
}

func TestQuizChartFailedOlderReadKeepsTheNewestBars(t *testing.T) {
	src := &quizOldFails{before: quizCutoff.Add(-100 * time.Hour)}
	body := quizPageBody(t, quizAllKinds(), src)
	chart := quizSeed(t, body)
	if !barTime(chart.Bars[len(chart.Bars)-1]).Equal(quizCutoff.Add(-time.Hour)) || !strings.Contains(body, "일부 저장 봉을 읽지 못했습니다.") {
		t.Fatalf("chart = %d bars: %s", len(chart.Bars), body)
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

// The browser's part (drawing, numbering, highlighting by tap) is tested by
// running the script itself. CI's runners have node.
func TestQuizChartScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node is needed to test assets/quiz-chart.js")
		}
		t.Skip("node is not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, node, "--test", "quiz-chart.test.cjs").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestQuizPageFocusUsesPublicWindowAndKeepsEvidencePrivate(t *testing.T) {
	detail := quizAllKinds()
	from := quizCutoff.Add(-525*time.Hour + 15*time.Minute)
	until := from.Add(3 * time.Hour)
	detail.Items[0].Focus = &predictions.QuizFocus{From: from, Until: until, ReferencePrices: []string{"123.4567"}}
	body := quizPageBody(t, detail, &quizBarSource{})
	before := quizSeed(t, body)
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
	after := quizSeed(t, revealBody)
	if len(after.Spots) == 0 || after.Spots[0].Item != 1 || !strings.Contains(revealBody, "quiz-card-label") {
		t.Fatal("the revealed view must pair the item's chart spots with evidence labels")
	}
}

// The notice reads the prompt's bar times (hk 9367): each case names the bars
// that are not stored and whether the cited ones hold any of them.
func TestQuizMissingBarsNoteReadsCitedTimes(t *testing.T) {
	const (
		inside  = "문제에 명시된 봉 구간에 빈 봉이 있습니다."
		outside = "문제에 명시된 봉 구간에는 빈 봉이 없습니다."
		uncited = "차트에 표시된 구간에 해당하는 봉 시각이 문제에 명시되어 있지 않습니다."
	)
	kst := func(value string) time.Time {
		at, err := time.ParseInLocation("2006-01-02 15:04", value, quizZone)
		if err != nil {
			t.Fatal(err)
		}
		return at.UTC()
	}
	// note is the notice for a chart of n slots from first, with gone missing.
	note := func(prompt string, cut time.Time, step time.Duration, first time.Time, n int, gone ...time.Time) string {
		slots := make([]jBar, n)
		for i := range slots {
			at := first.Add(time.Duration(i) * step)
			slots[i] = jBar{T: at.Unix(), S: "ok"}
			if slices.ContainsFunc(gone, at.Equal) {
				slots[i].S = "unknown"
			}
		}
		return quizMissingBarsNote(prompt, cut, step, slots)
	}
	check := func(name, got, want string) {
		t.Helper()
		if !strings.HasSuffix(got, want) {
			t.Errorf("%s: note = %q, want it to end %q", name, got, want)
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
		return note(prompt, cut, h, first, 36, at...)
	}

	check("on-screen format", hourly("2026-05-19 13:00 KST 봉을 보세요.", "2026-05-19 13:00"), inside)

	// A range is intersected with the chart, so an end at or past it still counts.
	for _, prompt := range []string{
		"2026-05-20 18:00 KST부터 2026-05-20 21:00 KST까지",
		"5월 20일 18:00 KST ~ 5월 20일 21:00 KST",
		"5월 20일 18:00 KST부터 가격이 올라 5월 20일 21:00 KST까지",
		"5월 20일 18:00 KST와 5월 20일 21:00 KST 사이",
		"2026-05-20T09:00Z 봉부터 2026-05-20T12:00Z 봉까지",
	} {
		check("last shown bar, "+prompt, hourly(prompt, "2026-05-20 20:00"), inside)
	}
	check("range around the chart", hourly("2026-05-01 09:00 KST부터 2026-06-01 09:00 KST까지", "2026-05-20 10:00"), inside)
	check("range before the chart", hourly("2026-05-01 09:00 KST부터 2026-05-02 09:00 KST까지", "2026-05-20 10:00"), uncited)
	// After the reveal the chart has a slot at the cutoff, which closed after it.
	check("first bar after the cutoff", note("5월 20일 18:00 KST부터 5월 20일 21:00 KST까지", cut, h, first, 40, cut), outside)

	// Two bars cited apart are not one range.
	for _, prompt := range []string{
		"5월 19일 13:00 KST 봉과 5월 20일 13:00 KST 봉을 비교하세요.",
		"2026-05-19 13:00 KST에서 돌파한 뒤 2026-05-20 13:00 KST에 되돌렸습니다.",
		"2026-05-19 13:00 KST, 2026-05-20 13:00 KST",
	} {
		check("separate bars, "+prompt, hourly(prompt, "2026-05-19 14:00", "2026-05-20 12:00"), outside)
		check("separate bar missing, "+prompt, hourly(prompt, "2026-05-20 13:00"), inside)
	}

	// A yearless time on a chart that crosses a new year.
	cut, first = kst("2027-01-02 09:00"), kst("2026-12-31 09:00")
	check("December before the new year", note("12월 31일 23:00 KST 봉", cut, h, first, 48, kst("2026-12-31 23:00")), inside)
	check("range across the new year", note("12월 31일 22:00 KST부터 1월 1일 02:00 KST까지", cut, h, first, 48, kst("2027-01-01 00:00")), inside)
	// A daily chart over a year long holds two January firsts.
	daily, old, recent := kst("2025-12-30 09:00"), kst("2026-01-01 09:00"), kst("2027-01-01 09:00")
	check("January is this year's", note("1월 1일 09:00 KST 봉", cut, 24*h, daily, 368, recent), inside)
	check("January is not last year's", note("1월 1일 09:00 KST 봉", cut, 24*h, daily, 368, old), outside)
}

// The item carries its public range and reference prices, so they are read
// with or without a chart.
func TestQuizPageShowsItemFocusWithoutAChart(t *testing.T) {
	detail := quizAllKinds()
	detail.Items[0].Focus = &predictions.QuizFocus{From: quizCutoff.Add(-5 * time.Hour), Until: quizCutoff,
		ReferencePrices: []string{"1234.5000", "96.5"}}
	const want = "공개 구간 2026-05-20 16:00 KST ~ 2026-05-20 21:00 KST · 기준가 1,234.5 / 96.5"
	for name, d := range map[string]predictions.QuizDetail{"unrevealed": detail, "revealed": revealed(detail)} {
		for chart, src := range map[string]chartapi.Source{"no chart": nil, "chart": &quizBarSource{}} {
			body := html.UnescapeString(quizPageBody(t, d, src))
			if strings.Count(body, want) != 1 || strings.Count(body, "quiz-item-focus") != 1 {
				t.Errorf("%s, %s: the focused item alone should read %q", name, chart, want)
			}
		}
	}
}
