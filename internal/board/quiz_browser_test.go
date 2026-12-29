package board

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// The question page at a phone's and a desktop's width, before and after the
// reveal (hk 10041), with a choice pressed while a save lands, with the phone
// chart folded over many reference prices (hk 10100), with the chart held
// back while the page is used (hk 10243), with the longest item questions
// and hints opened (hk 10324), with every structure chip on (hk 10755), and
// with typed prices and a number crowding the folded axis (hk 11616), and
// with reference prices spread over that axis (hk 11636).
func TestQuizQuestionPageInBrowser(t *testing.T) {
	chrome := testBrowser(t)
	for _, size := range []struct{ width, height int }{{360, 740}, {390, 844}, {600, 900}, {1280, 900}, {1440, 900}} {
		probes := map[string]string{}
		if size.width != 1280 && size.width != 600 { // separate widths for the date and tablet height checks
			probes = map[string]string{"before": quizProbeBefore, "after": quizProbeAfter, "press": quizProbePress,
				"hints": quizProbeHints, "hints-after": quizProbeHintsAfter}
		}
		if size.width < 600 { // only a phone folds the chart
			probes["answer-controls"] = quizProbeAnswerControls
			probes["folded"] = quizProbeFolded
			probes["crowded"] = quizProbeCrowded
			probes["spread"] = quizProbeSpread
		}
		if size.width == 390 || size.width == 1280 {
			probes["dates"] = quizProbeDates
		}
		if size.width == 390 {
			probes["deadline"] = quizProbeDeadline
			probes["held"] = quizProbeHeld
		}
		if size.width == 390 || size.width == 600 || size.width == 1280 {
			probes["layers"] = quizProbeLayers
		}
		for name, probe := range probes {
			t.Run(strconv.Itoa(size.width)+"/"+name, func(t *testing.T) {
				store := &sheetStore{detail: quizAllKinds()}
				switch name {
				case "answer-controls":
					items := store.detail.Items
					store.detail.Items = []predictions.QuizItemRow{items[1], items[4], items[2]}
					for i := range store.detail.Items {
						store.detail.Items[i].Seq = i + 1
					}
				case "deadline":
					store.detail = quizTwoStops()
					store.detail.Question.AnswerUntil = new(quizUntil.Add(-time.Minute))
				case "press":
					store.detail = quizTwoStops()
				case "folded":
					store.detail = quizEdgePrices()
				case "crowded":
					store.detail = quizCrowdedPrices()
				case "spread":
					store.detail = quizSpreadPrices()
				case "hints":
					store.detail = quizLongText()
				case "hints-after":
					store.detail = revealed(quizLongText())
				case "after":
					store.detail = revealed(store.detail)
					store.detail.Answers = []predictions.QuizAnswerRow{{
						ID: 1, QuestionID: 9, ItemSeq: 3, AnsweredBy: predictions.AnsweredByOperator, CreatedAt: quizCutoff,
						Answer: json.RawMessage(`{"entry":"103","stop":"96","tp1":"123","tp2":"138","decision":"enter"}`),
					}}
				}
				bars := quizBrowserBars{}
				if name == "crowded" { // nine-digit prices leave no room beside a price tag
					bars.unit = quizCrowdedUnit
				}
				if name == "spread" { // hundredths of the shown range are whole prices
					bars.unit = quizSpreadUnit
				}
				if name == "held" { // one missing bar gives the chart a note to show
					bars.gap = quizCutoff.Add(-5 * time.Hour)
				}
				h, err := New(&fixture{}, WithQuiz(store), WithQuizBars(bars))
				if err != nil {
					t.Fatal(err)
				}
				runQuizBrowserProbe(t, chrome, h, size.width, size.height, probe)
			})
		}
	}
	t.Run("chart status", func(t *testing.T) { runQuizChartStatusCases(t, chrome) })
	t.Run("list", func(t *testing.T) { runQuizListBrowserCases(t, chrome) })
	t.Run("drill", func(t *testing.T) { runQuizDrillBrowserCases(t, chrome) })
	t.Run("navigation", func(t *testing.T) { runQuizNavigationCases(t, chrome) })
	t.Run("kinds", func(t *testing.T) { runQuizKindLayoutCases(t, chrome) })
}

func runQuizChartStatusCases(t *testing.T, chrome string) {
	const filling = "지금 풀 수 있습니다. 앞쪽 봉은 더 받는 중입니다."
	const ended = "지금 풀 수 있습니다. 앞쪽 봉 일부는 없습니다."
	const firstNote = "문제 구간의 봉 1개를 읽지 못했습니다. 잠시 뒤 다시 열어 주세요."
	for _, tc := range []struct {
		name, replies, line string
		refill              bool
	}{
		{"filling-solvable", "chart(5, true, true)", filling, false},
		{"filling-zone", "chart(5, true)", "문제에 필요한 봉을 받는 중입니다. 잠시 뒤에 풀어 주세요.", false},
		{"filling-no-zone", "chart(5)", "빠진 봉을 받아 오는 중입니다.", false},
		{"ended-solvable", "chart(5, true, true), chart(5, true, true), chart(5, true, true)", ended, true},
		{"ended-incomplete", "chart(5, true), chart(5, true), chart(5, true)", firstNote, true},
		{"complete", "chart(0, true, true)", "", false},
		{"first-chart", "chartless, chart(5, true, true)", filling, false},
		{"first-chart-note", "chartless, chart(5, true), chartless, chartless", firstNote, true},
		{"better-chart", "worse, chartless, chart(5, true, true)", filling, false},
		{"better-chart-note", "worse, chartless, chart(5, true), chartless, chartless", firstNote, true},
		{"failed", "500", "차트를 불러오지 못했습니다.", false},
		{"fill-failed", "chart(5, true, true), 404", "빠진 봉을 받지 못했습니다.", true},
		{"stale", "chart(5, true, true), 409", "문제의 공개 상태가 바뀌었습니다. 화면을 새로 고치세요.", false},
	} {
		sizes := [][2]int{{390, 844}}
		if tc.name == "filling-solvable" || tc.name == "complete" {
			sizes = append(sizes, [2]int{1440, 900})
		}
		for _, size := range sizes {
			t.Run(tc.name+"/"+strconv.Itoa(size[0]), func(t *testing.T) {
				detail := quizAllKinds()
				detail.Question.Prompt = "2026-05-20 18:00 KST 봉을 보고 답하세요."
				h, err := New(&fixture{}, WithQuiz(&sheetStore{detail: detail}), WithQuizBars(quizBrowserBars{}))
				if err != nil {
					t.Fatal(err)
				}
				probe := quizProbeChartStatus + "\nawait check([" + tc.replies + "], " +
					strconv.Quote(tc.line) + ", " + strconv.FormatBool(tc.refill) + ");"
				runQuizBrowserProbe(t, chrome, h, size[0], size[1], probe)
			})
		}
	}
}

// The concept drill (hk 10353) in every state of its look, with its text
// doubled, and pressed.
func runQuizDrillBrowserCases(t *testing.T, chrome string) {
	run := func(name, path string, store QuizStore, width, height int, probe string) {
		t.Run(strconv.Itoa(width)+"/"+name, func(t *testing.T) {
			runQuizListProbe(t, chrome, store, path, width, height, quizDrillProbeHelpers+probe, true)
		})
	}
	for _, size := range []struct{ width, height int }{{360, 740}, {390, 844}, {1100, 900}, {1200, 900}, {1440, 900}} {
		for _, state := range quizDrillStates {
			run(state.name, state.path, drillFixture{questions: state.questions()}, size.width, size.height, "drillLayout();")
		}
	}
	for _, state := range quizDrillStates {
		if state.name == "three groups" || state.name == "three steps" {
			run("double/"+state.name, state.path, drillFixture{questions: state.questions()}, 390, 844, quizDrillProbeDouble)
		}
	}
	const concept = "/quiz/drill?concept=market_structure"
	for _, size := range []struct{ width, height int }{{390, 844}, {1440, 900}} {
		run("press cards", "/quiz/drill", drillFixture{questions: drillBoard()}, size.width, size.height, quizDrillProbeCards)
		run("press question", concept, drillFixture{questions: drillThreeSteps()}, size.width, size.height, quizDrillProbeQuestion)
		t.Run(strconv.Itoa(size.width)+"/next and back", func(t *testing.T) {
			runQuizDrillBackProbe(t, chrome, drillFixture{questions: drillThreeSteps()}, concept, size.width, size.height)
		})
	}
}

// The question list (hk 10303) in every state of its look, at a phone's widths
// and at the three desktop layouts.
func runQuizListBrowserCases(t *testing.T, chrome string) {
	for _, size := range []struct{ width, height int }{{360, 740}, {390, 844}, {1100, 900}, {1200, 900}, {1360, 900}, {1440, 900}} {
		for _, state := range quizListStates {
			t.Run(strconv.Itoa(size.width)+"/"+state.name, func(t *testing.T) {
				probe := "layout();"
				if state.name == "open" {
					probe = quizListProbeOpen
				}
				runQuizListProbe(t, chrome, state.store(), state.path, size.width, size.height, probe, true)
			})
		}
	}
	for _, size := range []struct{ width, height int }{{390, 844}, {1440, 900}} {
		for _, tc := range []struct {
			name, path, probe string
			script            bool
		}{
			{"prompts", "/quiz", quizListProbePrompts, true},
			{"replaced", "/quiz?tab=archived", quizListProbeReplaced, true},
			{"more", "/quiz?show=40#quiz-9", quizListProbeAnchor, true},
			{"no script", "/quiz", quizListProbeNoScript, false},
		} {
			t.Run(strconv.Itoa(size.width)+"/"+tc.name, func(t *testing.T) {
				runQuizListProbe(t, chrome, quizListBoard(), tc.path, size.width, size.height, tc.probe, tc.script)
			})
		}
	}
}

// runQuizListProbe loads a list page and runs probe on it. Without script the
// page's own script is served empty.
func runQuizListProbe(t *testing.T, chrome string, store QuizStore, path string, width, height int, probe string, script bool) {
	t.Helper()
	h, err := New(&fixture{}, WithQuiz(store))
	if err != nil {
		t.Fatal(err)
	}
	js := quizProbeHelpers + quizListBrowserProbe + "\nconst WIDTH = " + strconv.Itoa(width) + ";\nasync function probe() {" + probe + "}"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(auth.WithIdentity(r.Context(), quizOperator))
		switch {
		case r.URL.Path == "/quiz-probe.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, js)
		case r.URL.Path == "/assets/quiz-list.js" && !script:
			w.Header().Set("Content-Type", "text/javascript")
		case r.URL.Path == "/quiz-probe-frame":
			// The probe's bound, in wall time, on the frame that sizes the
			// prompts.
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
				w.WriteHeader(http.StatusNoContent)
			}
		case r.URL.Path == "/quiz", r.URL.Path == "/quiz/drill":
			page := httptest.NewRecorder()
			h.ServeHTTP(page, r)
			for name, values := range page.Header() {
				w.Header()[name] = values
			}
			_, _ = io.WriteString(w, strings.Replace(page.Body.String(), "<head>", `<head><script src="/quiz-probe.js"></script>`, 1))
		default:
			h.ServeHTTP(w, r)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dom := browserDOM(ctx, t, chrome, server.URL+path, width, height, quizProbeDone, "--hide-scrollbars")
	match := regexp.MustCompile(`data-quiz-probe="([^"]+)"`).FindSubmatch(dom)
	if len(match) != 2 || string(match[1]) != "ok" {
		t.Fatalf("browser probe failed: %q", match)
	}
}

// quizTwoStops has two saved stops before a plan, which offers both.
func quizTwoStops() predictions.QuizDetail {
	d := quizAllKinds()
	level, plan := d.Items[1], d.Items[2]
	d.Items = []predictions.QuizItemRow{level, level, plan}
	for i := range d.Items {
		d.Items[i].Seq = i + 1
	}
	for i, price := range []string{"95", "90"} {
		d.Answers = append(d.Answers, predictions.QuizAnswerRow{
			ID: int64(i + 1), QuestionID: 9, ItemSeq: i + 1, AnsweredBy: predictions.AnsweredByOperator, CreatedAt: quizCutoff,
			Answer: json.RawMessage(`{"price":"` + price + `"}`),
		})
	}
	return d
}

// quizLongText gives every item the longest question and three of the longest
// hints, mostly without a space to break at.
func quizLongText() predictions.QuizDetail {
	d := quizAllKinds()
	for i := range d.Items {
		d.Items[i].Question = strings.Repeat("W", predictions.MaxQuizItemLine)
		d.Items[i].Hints = []string{
			strings.Repeat("W", predictions.MaxQuizItemLine),
			strings.Repeat("9", predictions.MaxQuizItemLine),
			strings.Repeat("가격이 ", predictions.MaxQuizItemLine/4),
		}
	}
	return d
}

// quizEdgePrices has two plans with the most reference prices a focus takes,
// all above the bars for the first and all below them for the second.
func quizEdgePrices() predictions.QuizDetail {
	d := quizAllKinds()
	plan := d.Items[2]
	d.Items = []predictions.QuizItemRow{plan, plan}
	for i := range d.Items {
		d.Items[i].Seq = i + 1
		var prices []string
		for n := range predictions.MaxQuizFocusPrices {
			price := 158_500_000 + n*1_000_000
			if i == 1 {
				price = n + 1
			}
			prices = append(prices, strconv.Itoa(price))
		}
		d.Items[i].Focus = &predictions.QuizFocus{From: quizCutoff.Add(-24 * time.Hour), Until: quizCutoff.Add(-time.Hour), ReferencePrices: prices}
	}
	return d
}

// quizCrowdedUnit scales the browser bars to nine-digit prices.
const quizCrowdedUnit = 1_500_000

// quizCrowdedPrices has one plan with eight reference prices inside the bars'
// range.
func quizCrowdedPrices() predictions.QuizDetail {
	d := quizAllKinds()
	d.Items = []predictions.QuizItemRow{d.Items[2]}
	d.Items[0].Seq = 1
	var prices []string
	for _, level := range []int{96, 98, 101, 104, 106, 108, 110, 112} {
		prices = append(prices, strconv.Itoa(level*quizCrowdedUnit))
	}
	d.Items[0].Focus = &predictions.QuizFocus{From: quizCutoff.Add(-24 * time.Hour), Until: quizCutoff.Add(-time.Hour), ReferencePrices: prices}
	return d
}

// quizSpreadUnit scales the browser bars for quizSpreadPrices.
const quizSpreadUnit = 100

// quizSpreadPrices has one plan with eight reference prices spread over the
// range the bars show, 9,400 to 11,400 and its margins: rows about 10px apart
// with one wider gap, so that tags placed one by one leave no room for all.
func quizSpreadPrices() predictions.QuizDetail {
	d := quizCrowdedPrices()
	d.Items[0].Focus.ReferencePrices = []string{"11330", "11100", "10865", "10400", "10170", "9935", "9700", "9470"}
	return d
}

// Use plausible OHLC ranges so the evidence and key prices are visible
// together in the real browser.
type quizBrowserBars struct {
	gap  time.Time // the hour that is not stored
	unit int       // multiplies every price; 0 is 1
}

func (b quizBrowserBars) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	var out chartapi.Response
	for at := q.From; at.Before(q.To); at = at.Add(time.Minute) {
		if !b.gap.IsZero() && at.Truncate(time.Hour).Equal(b.gap) {
			out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: chartapi.StatusNotCollected})
			continue
		}
		hour := int(at.Unix() / 3600)
		level := 95 + hour%17
		open, close := level, level+2
		if hour%3 == 0 {
			open, close = close, open
		}
		price := func(p int) string { return strconv.Itoa(p * max(b.unit, 1)) }
		out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: chartapi.StatusConfirmed, Bar: &chartapi.Bar{
			Open: price(open), Close: price(close), Low: price(level - 1), High: price(level + 3), Volume: "1",
		}})
	}
	return out, nil
}

func runQuizBrowserProbe(t *testing.T, chrome string, h http.Handler, width, height int, probe string) {
	t.Helper()
	status := strings.HasPrefix(probe, quizProbeChartStatus)
	held := probe == quizProbeHeld || status // the probe controls when the chart arrives
	release := make(chan struct{})
	var released sync.Once
	script := quizBrowserProbe + "\nconst WIDTH = " + strconv.Itoa(width) + ";\nconst HELD = " + strconv.FormatBool(held) +
		";\nasync function probe() {" + probe + "}"
	if probe == quizProbeDates {
		script += quizProbeDatesSetup
	}
	if probe == quizProbeCrowded {
		script += quizProbeCrowdedSetup
	}
	if status {
		script += quizProbeChartStatusSetup
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(auth.WithIdentity(r.Context(), quizOperator))
		switch r.URL.Path {
		case "/quiz-probe.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, script)
		case "/quiz/9/layers":
			if probe != quizProbeLayers || r.URL.RawQuery != "revealed=0" {
				h.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, quizLayersFixture())
		case "/quiz-probe-release":
			released.Do(func() { close(release) })
			w.WriteHeader(http.StatusNoContent)
		case "/quiz/9/chart":
			if held {
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			h.ServeHTTP(w, r)
		case "/quiz-probe-frame":
			// The probe's bound, in wall time, on the chart's redraw.
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
				w.WriteHeader(http.StatusNoContent)
			}
		case "/quiz/9":
			page := httptest.NewRecorder()
			h.ServeHTTP(page, r)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, strings.Replace(page.Body.String(), "<head>", `<head><script src="/quiz-probe.js"></script>`, 1))
		default:
			h.ServeHTTP(w, r)
		}
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dom := browserDOM(ctx, t, chrome, server.URL+"/quiz/9", width, height, quizProbeDone, "--hide-scrollbars")
	match := regexp.MustCompile(`data-quiz-probe="([^"]+)"`).FindSubmatch(dom)
	if len(match) != 2 || string(match[1]) != "ok" {
		t.Fatalf("browser probe failed: %q", match)
	}
}

// quizProbeDone is true once a quiz probe has reported.
const quizProbeDone = "document.documentElement.dataset.quizProbe"

const quizProbeHelpers = `
const report = (result) => { document.documentElement.dataset.quizProbe = result; };
const expect = (condition, message) => { if (!condition) throw new Error(message); };
const wait = () => new Promise((resolve) => setTimeout(resolve, 80));
const one = (selector) => document.querySelector(selector);
const all = (selector) => Array.from(document.querySelectorAll(selector));
const shown = (el) => el.getClientRects().length > 0 && getComputedStyle(el).visibility !== 'hidden';
let pageError;
window.addEventListener('error', ({message}) => { pageError = message + ' stage=' + window.stage + ' changed=' + (window.changed || []).slice(0, 6).join('|'); });
// until resolves once the page is as find says. It waits for no frame: these
// are states of the document, and headless frames can be slow to come. One that
// never holds leaves no report when the test's time ends.
const until = (find) => new Promise((resolve) => {
  if (find()) return resolve();
  const seen = new MutationObserver(() => { if (find()) { seen.disconnect(); resolve(); } });
  seen.observe(document.body, {childList: true, subtree: true, attributes: true, characterData: true});
});
`

const quizBrowserProbe = quizProbeHelpers + `
// The chart creates price tags in its animation-frame callback, and redraws
// after the fold resizes it. renderedTag waits for the tag, then two frames
// more, and looks it up again. A local request bounds the wait in wall time:
// when it ends first, the probe fails.
const nextFrame = () => new Promise((resolve) => requestAnimationFrame(resolve));
async function renderedTag(axis, find, what, frame = nextFrame) {
  const pending = new AbortController();
  let observer;
  const redrawn = async () => {
    if (!find()) {
      await new Promise((resolve) => {
        observer = new MutationObserver(() => { if (find()) resolve(); });
        observer.observe(axis, {childList: true});
      });
    }
    await frame();
    await frame();
    return find();
  };
  const late = fetch('/quiz-probe-frame', {signal: pending.signal}).then(() => {
    throw new Error('timed out waiting for ' + what);
  });
  try {
    return await Promise.race([redrawn(), late]);
  } finally {
    observer?.disconnect();
    pending.abort();
  }
}
// chartDrawn waits for the chart, which arrives after the page.
const chartDrawn = () => until(() => one('.quiz-chart-loading').hidden && one('.quiz-chart-canvas canvas'));
// layout is what every state of the page keeps.
function layout() {
  expect(innerWidth === WIDTH, 'width is ' + innerWidth);
  expect(document.documentElement.scrollWidth <= WIDTH, 'sideways scroll: ' + document.documentElement.scrollWidth);
  for (const el of all('button, summary').filter(shown)) {
    const box = el.getBoundingClientRect();
    expect(box.height >= 44 && box.width >= 44, 'small target ' + el.className + ' ' + el.textContent.trim() + ' ' + box.width + 'x' + box.height);
  }
  for (const el of all('input:not([type=hidden]):not([type=radio]):not([type=checkbox]), select, textarea').filter(shown)) {
    expect(parseFloat(getComputedStyle(el).fontSize) >= 16, 'small input ' + el.name);
  }
  expect(one('.quiz-chart-canvas canvas'), 'no chart');
  const height = WIDTH < 600 ? 287 : WIDTH >= 1000 ? 520 : 360;
  const expected = document.body.classList.contains('quiz-price-focus') ? 120 : height;
  expect(one('.quiz-chart-canvas').clientHeight === expected, 'chart height ' + one('.quiz-chart-canvas').clientHeight);
  for (const el of all('.quiz-prompt, .quiz-line, .quiz-save, .quiz-bar-warning, .quiz-r-box p').filter(shown)) {
    expect(parseFloat(getComputedStyle(el).fontSize) >= 14, 'small reading text ' + el.className);
  }
  for (const el of all('.quiz-axis-tag, .quiz-chart-head, .quiz-bar-values').filter(shown)) {
    expect(parseFloat(getComputedStyle(el).fontSize) >= (WIDTH >= 1000 ? 13 : 12), 'small chart text ' + el.className);
  }
}
window.addEventListener('load', async () => {
  try {
    if (!HELD) {
      await wait();
      expect(!pageError, pageError);
      await chartDrawn();
    }
    await probe();
    expect(!pageError, pageError);
    report('ok');
  } catch (err) { report(err.message); }
});
`

const quizChartHintText = "봉을 누르면 시·고·저·종이 나옵니다. 좌우로 밀거나 두 손가락으로 확대할 수 있습니다. 시각은 KST."

const quizProbeChartStatusSetup = `
const chartRequests = [];
const realFetch = window.fetch;
window.fetch = (url, options) => {
  if (typeof url !== 'string' || !url.startsWith('/quiz/9/chart?')) return realFetch(url, options);
  return new Promise((resolve) => chartRequests.push(resolve));
};
const realTimeout = window.setTimeout;
window.setTimeout = (fn, ms, ...args) => realTimeout(fn, [5000, 10000, 20000, 40000, 60000].includes(ms) ? 0 : ms, ...args);
`

var quizProbeChartStatus = `
const cutoff = Date.UTC(2026, 4, 20, 12) / 1000;
const bars = Array.from({length: 60}, (_, i) => {
  const o = 100 + i % 7, c = 100 + (i * 3) % 10;
  return {t: cutoff - (60 - i) * 3600, s: 'ok', o: String(o), h: String(Math.max(o, c) + 2),
    l: String(Math.min(o, c) - 2), c: String(c)};
});
function chart(missing, hasZone = false, solvable = false) {
  return {chart: {tf: '1h', bars: bars.map((bar, i) => i >= missing ? bar : {t: bar.t, s: 'unknown'})},
    missing: missing > 0, missing_bars: missing, has_zone: hasZone, solvable,
    notes: ['문제 구간의 봉 1개를 읽지 못했습니다. 잠시 뒤 다시 열어 주세요.', '두 번째 안내']};
}
const chartless = {chart: null, missing: true, missing_bars: 1, notes: ['차트 없는 응답']};
const worse = {...chart(6, true), notes: ['처음 그린 차트의 안내']};
async function check(replies, line, refill) {
  for (const reply of replies) {
    while (!chartRequests.length) await wait();
    chartRequests.shift()(typeof reply === 'number' ? {status: reply, ok: false} : {ok: true, json: async () => reply});
  }
  await wait();
  const lines = all('.quiz-chart-loading, .quiz-chart-note-list p, .quiz-chart-short p').filter(shown);
  expect(lines.length === Number(Boolean(line)), 'status count ' + lines.map((p) => p.textContent).join(' | '));
  if (line) expect(lines[0].textContent === line, 'status ' + lines[0].textContent + ', expected ' + line);
  expect(shown(one('.quiz-refill')) === refill, 'refill visibility');
  if (!line) {
    const hint = one('.quiz-chart-hint');
    expect(shown(hint) && hint.textContent === ` + strconv.Quote(quizChartHintText) + `, 'complete chart hint');
  }
}
`

const quizProbeAnswerControls = `
const bar = one('.quiz-bar');
const height = bar.getBoundingClientRect().height;
expect(height > 0, 'bar is missing');
let controls = 0;
for (const step of all('.quiz-step')) {
  step.click();
  for (const field of all('.quiz-answer input:not([type=hidden]), .quiz-answer select, .quiz-answer textarea').filter(shown)) {
    field.blur();
    scrollTo(0, 0);
    field.focus();
    await wait();
    const bottom = field.getBoundingClientRect().bottom;
    const top = shown(bar) ? bar.getBoundingClientRect().top : innerHeight - height;
    expect(bottom <= top + 0.5, field.name + ' under bar: ' + bottom + ' > ' + top);
    expect(document.documentElement.scrollWidth === innerWidth, 'sideways scroll at ' + field.name);
    controls++;
  }
}
expect(controls === 14, 'focused ' + controls + ' controls');
document.activeElement.blur();

async function checkCount(n) {
  const text = '3문항 중 ' + n + '개 답함';
  const count = one('.quiz-count');
  await until(() => count.textContent === text);
  const page = new DOMParser().parseFromString(await (await fetch('/quiz/9')).text(), 'text/html');
  expect(page.querySelector('.quiz-count').textContent === text, 'server and script count differ at ' + n);
}
await checkCount(0);
const price = one('input[name=price]');
price.value = '92';
price.dispatchEvent(new Event('change', {bubbles: true}));
await checkCount(1);
one('.quiz-answer input[name=correct]').click();
await checkCount(2);
for (const [name, value] of [['entry', '100'], ['stop', '95'], ['tp1', '110'], ['tp2', '120']]) {
  const field = one('input[name=' + name + ']');
  field.value = value;
  field.dispatchEvent(new Event('input', {bubbles: true}));
}
one('.quiz-answer input[name=decision][value=enter]').click();
await checkCount(3);
`

const quizProbeDeadline = `
expect(one('#quiz-deadline').textContent.includes('기한이 지났습니다'), 'practice warning');
const price = one('input[name=price]');
price.value = '87';
price.dispatchEvent(new Event('change', {bubbles: true}));
const status = price.form.querySelector('.quiz-save');
await until(() => status.dataset.state === 'saved' || status.dataset.state === 'failed');
expect(status.textContent.includes('연습(늦음)') && status.textContent.includes('95'), status.textContent);
expect(!price.disabled && price.value === '87', 'practice form');
`

const quizProbeBefore = `
const slots = all('.quiz-slot');
const visible = () => slots.filter(shown).map((s) => s.dataset.seq).join();
expect(slots.length === 7 && visible() === '1', 'visible items ' + visible());
const [chart, side] = [one('.quiz-chart'), one('.quiz-side')];
if (WIDTH >= 1000) {
  expect(chart.getBoundingClientRect().right <= side.getBoundingClientRect().left, 'chart is not left of the item card');
} else {
  expect(chart.getBoundingClientRect().bottom <= side.getBoundingClientRect().top, 'item card is not below the chart');
  const bar = one('.quiz-bar').getBoundingClientRect();
  expect(Math.abs(bar.bottom - innerHeight) < 1, 'bar is not at the bottom: ' + bar.bottom);
}
// Every item, one at a time, keeps the layout.
for (let i = 1; i <= 7; i++) {
  expect(visible() === String(i), 'item ' + i + ' visible ' + visible());
  layout();
  if (i < 7) one('.quiz-step-move[data-move="1"]').click();
}
one('.quiz-step[data-step="3"]').click();
const entry = one('.quiz-slot[data-seq="3"] input[name="entry"]');
const stop = one('.quiz-slot[data-seq="3"] input[name="stop"]');
const tp1 = one('.quiz-slot[data-seq="3"] input[name="tp1"]');
const tp2 = one('.quiz-slot[data-seq="3"] input[name="tp2"]');
entry.focus();
for (const [input, value] of [[entry, '158500000'], [stop, '153500000'], [tp1, '168500000'], [tp2, '178500000']]) {
  input.value = value;
  input.dispatchEvent(new Event('input', {bubbles: true}));
}
const axis = one('.quiz-axis-labels');
const label = await renderedTag(axis, () => all('.quiz-axis-tag').find((tag) => tag.textContent.includes('158,500,000')), 'the typed price');
// A request that ends before the frames is a failure, not a stale tag.
if (WIDTH === 390) {
  let failure = 'none';
  await renderedTag(axis, () => label, 'a redraw', () => new Promise(() => {})).catch((err) => { failure = err.message; });
  expect(failure === 'timed out waiting for a redraw', 'timeout passed as ' + failure);
}
layout();
expect(label, 'nine-digit price absent');
expect(label.scrollWidth <= label.clientWidth, 'nine-digit price clipped');
const axisBox = axis.getBoundingClientRect();
if (WIDTH < 600) expect(axisBox.width <= 100, 'axis width ' + axisBox.width);
const labels = all('.quiz-axis-tag').map((el) => el.getBoundingClientRect());
expect(labels.every((box, i) => i === 0 || box.top >= labels[i - 1].bottom), 'price labels overlap');
expect(labels.every((box) => box.top >= axisBox.top), 'price label above pane');
if (WIDTH < 600) {
  for (const sel of ['.quiz-prompt', '.quiz-line', '.quiz-bar']) expect(!shown(one(sel)), 'visible while folded ' + sel);
}
stop.focus();
layout();
stop.blur();
entry.value = '92222';
entry.dispatchEvent(new Event('input', {bubbles: true}));
entry.focus(); entry.blur();
layout();
expect(entry.value === '92,222', 'price shows ' + entry.value);
scrollTo(0, 200);
const before = scrollY;
one('.quiz-step[data-step="4"]').click();
expect(Math.abs(scrollY - before) < 2, 'scroll moved ' + before + ' to ' + scrollY);
if (WIDTH < 600) expect(Math.abs(chart.getBoundingClientRect().top) < 1, 'chart does not stick');
one('.quiz-step[data-step="3"]').click();
expect(entry.value === '92,222', 'typed text lost: ' + entry.value);
scrollTo(0, 0);
// The sheet holds the focus, and gives it back to the button that opened it.
const opener = one('.quiz-reveal button');
const dialog = one('.quiz-sheet');
const open = async () => {
  opener.focus();
  const at = opener.getBoundingClientRect();
  opener.click();
  await wait();
  expect(dialog.open && dialog.contains(document.activeElement), 'sheet did not take the focus');
  return at;
};
const at = await open();
layout();
const ok = one('.quiz-confirm button').getBoundingClientRect();
expect(ok.bottom <= at.top || ok.top >= at.bottom || ok.right <= at.left || ok.left >= at.right, 'confirm sits on the opening button');
opener.focus();
expect(dialog.contains(document.activeElement), 'focus left the sheet');
document.activeElement.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true}));
await wait();
expect(!dialog.open && document.activeElement === opener, 'Escape did not close and return');
await open();
one('.quiz-sheet-cancel').click();
await wait();
expect(!dialog.open && document.activeElement === opener, 'cancel did not close and return');
`

var quizProbeAfter = `
expect(one('.quiz-chart-hint').textContent ===
  '점선 오른쪽이 문제 시점 뒤의 흐름입니다. 번호를 누르면 그 자리만 강조합니다. ' + ` + strconv.Quote(quizChartHintText) + `, 'revealed chart hint');

await renderedTag(one('.quiz-axis-labels'), () => all('.quiz-axis-mine').find((tag) => tag.textContent.startsWith('내 진입')), 'the saved answer line');
layout();
expect(all('.quiz-item').length === 7, 'items ' + all('.quiz-item').length);
expect(all('.quiz-axis-tag').some((el) => el.classList.contains('quiz-axis-mine') && el.textContent.startsWith('내 진입')), 'no saved answer line');
expect(!one('.quiz-mark-bar'), 'revealed mark button');
const axis = one('.quiz-axis-labels').getBoundingClientRect();
const tags = all('.quiz-axis-tag').map((tag) => tag.getBoundingClientRect());
for (const [i, box] of tags.entries()) {
  expect(box.top >= axis.top, 'revealed tag above the price axis');
  expect(!tags.slice(i + 1).some((other) =>
    box.left < other.right && other.left < box.right && box.top < other.bottom && other.top < box.bottom
  ), 'revealed tags overlap');
}
const canvas = one('.quiz-chart-canvas');
const defined = canvas.getBoundingClientRect();
for (const type of ['pointerdown', 'pointerup']) {
  canvas.dispatchEvent(new PointerEvent(type, {clientX: defined.left + 60, clientY: defined.top + 40, isPrimary: true}));
}
expect(shown(one('.quiz-bar-info')) && one('.quiz-bar-values').textContent.includes('KST'), 'no tapped bar values');
for (const item of all('.quiz-item')) {
  const [key, mine] = Array.from(item.querySelectorAll('.quiz-compare > div'), (d) => d.getBoundingClientRect());
  expect(key.right <= mine.left && Math.abs(key.top - mine.top) < 1, 'key and answer are not side by side');
}
const rating = one('.quiz-rating');
expect(!rating.open, 'rating is not folded');
rating.open = true;
const menu = one('.quiz-menu');
menu.open = true;
layout();
`

// A save response widens the first choice while the second is pressed: the
// second stays under the pointer, its click lands once, and the saved state is
// drawn after the press.
const quizProbePress = `
one('.quiz-step[data-step="3"]').click();
const form = one('.quiz-slot[data-seq="3"] form');
const choices = () => Array.from(form.querySelector('.quiz-stop-choices').children);
const texts = () => choices().map((b) => b.textContent).join(' | ');
const both = '1번 값 넣기 · 95 | 2번 값 넣기 · 90';
expect(texts() === both, 'choices ' + texts());
// A price input holds the focus, so on a phone the chart is folded.
form.querySelector('input[name="entry"]').focus();
const send = window.fetch;
let replied;
window.fetch = (url, options) => {
  const sent = send(url, options);
  if (options?.method === 'POST') replied = sent.then((response) => response.clone().json());
  return sent;
};
const status = one('.quiz-slot[data-seq="1"] .quiz-save');
const price = one('.quiz-slot[data-seq="1"] input[name="price"]');
price.value = '158500000';
price.dispatchEvent(new Event('change', {bubbles: true}));
expect(replied, 'item 1 was not posted');
const choice = choices()[1];
choice.scrollIntoView({block: 'center'});
const box = choice.getBoundingClientRect();
const point = {clientX: box.left + 8, clientY: box.top + box.height / 2, bubbles: true};
const under = () => document.elementFromPoint(point.clientX, point.clientY);
expect(under() === choice, 'the pointer is not on the choice');
const pointer = {...point, pointerId: 1, pointerType: 'mouse', isPrimary: true};
choice.dispatchEvent(new PointerEvent('pointerdown', {...pointer, buttons: 1}));
choice.dispatchEvent(new MouseEvent('mousedown', {...point, buttons: 1}));
choice.focus();
const reply = await replied;
expect(reply.saved, 'item 1 was not saved: ' + reply.message);
await wait();
expect(under() === choice, 'the save moved the choice from under the pointer to ' + under()?.textContent.trim());
expect(texts() === both, 'choices redrawn under the press: ' + texts());
expect(status.textContent === '저장 중…', 'the save line was drawn under the press: ' + status.textContent);
const stop = form.querySelector('input[name="stop"]');
let changes = 0;
stop.addEventListener('change', () => changes++);
const target = under();
target.dispatchEvent(new PointerEvent('pointerup', {...pointer, buttons: 0}));
target.dispatchEvent(new MouseEvent('mouseup', point));
target.click();
await wait();
expect(changes === 1 && stop.value === '90', 'the click took effect ' + changes + ' times, stop ' + stop.value);
expect(status.textContent.startsWith('저장됨 '), 'the saved state is not drawn: ' + status.textContent);
expect(texts() === '1번 값 넣기 · 158,500,000', 'choices after the press: ' + texts());
`

// All eight reference prices fit on the axis, including when folded.
const quizProbeFolded = `
const axis = one('.quiz-axis-labels');
const twoFrames = () => renderedTag(axis, () => true, 'two frames');
for (const [seq, arrow] of [['1', '↑'], ['2', '↓']]) {
  one('.quiz-step[data-step="' + seq + '"]').click();
  for (const folded of [false, true]) {
    const entry = one('.quiz-slot[data-seq="' + seq + '"] input[name="entry"]');
    if (folded) entry.focus();
    else document.activeElement.blur();
    const height = one('.quiz-chart-canvas').clientHeight;
    expect(height === (folded ? 120 : 287), 'chart height ' + height);
    await twoFrames();
    await twoFrames(); // the resize draws on the frame after it
    one('.quiz-spots').quizRedraw();
    await twoFrames();
    const labels = all('.quiz-axis-tag').filter((tag) => tag.textContent.startsWith('기준가 ')).map((tag) => {
      const box = tag.getBoundingClientRect();
      const pane = axis.getBoundingClientRect();
      return {text: tag.textContent, arrow: tag.dataset.edge, left: box.left - pane.left, right: box.right - pane.left,
        top: box.top - pane.top, bottom: box.bottom - pane.top, width: pane.width, height: pane.height};
    });
    expect(labels.length === 8 && labels.every((l) => l.arrow === arrow),
      arrow + ' labels ' + labels.map((l) => l.text).join(', '));
    for (const [i, a] of labels.entries()) {
      expect(a.left >= 0 && a.right <= a.width && a.top >= 0 && a.bottom <= a.height,
        a.text + ' leaves the ' + a.width + 'x' + a.height + ' pane: ' + [a.left, a.top, a.right, a.bottom].map(Math.round));
      for (const b of labels.slice(i + 1)) {
        expect(!(a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom), a.text + ' covers ' + b.text);
      }
    }
  }
}
`

// A chart sends evidence only after the reveal, when nothing is typed: the
// crowded case adds one evidence price to the chart's answer.
const quizProbeCrowdedSetup = `
const realFetch = window.fetch;
window.fetch = async (url, options) => {
  const response = await realFetch(url, options);
  if (typeof url !== 'string' || !url.startsWith('/quiz/9/chart?')) return response;
  const reply = await response.json();
  reply.chart.spots = [{n: 1, item: 1, shape: 'line', kind: 'level', t: reply.chart.bars.at(-1).t, price: '169500000'}];
  return new Response(JSON.stringify(reply), {status: response.status});
};
`

// The folded chart's 92 px pane cannot hold four typed prices and eight
// reference tags: the typed prices and the number stay, reference tags give
// way, and every reference line is still drawn.
const quizProbeCrowded = `
let y;
const lines = new Set();
const {moveTo, stroke} = CanvasRenderingContext2D.prototype;
CanvasRenderingContext2D.prototype.moveTo = function (x, at) { y = at; return moveTo.call(this, x, at); };
CanvasRenderingContext2D.prototype.stroke = function (...args) {
  if (this.strokeStyle === '#0e6a60' && this.getLineDash().join() === '3,4') lines.add(y);
  return stroke.apply(this, args);
};
const axis = one('.quiz-axis-labels');
const twoFrames = () => renderedTag(axis, () => true, 'two frames');
one('.quiz-step[data-step="1"]').click();
const field = (name) => one('.quiz-slot[data-seq="1"] input[name="' + name + '"]');
field('entry').focus();
for (const [name, value] of [['entry', '145500000'], ['stop', '142500000'], ['tp1', '148500000'], ['tp2', '171000000']]) {
  field(name).value = value;
  field(name).dispatchEvent(new Event('input', {bubbles: true}));
}
expect(one('.quiz-chart-canvas').clientHeight === 120, 'chart is not folded: ' + one('.quiz-chart-canvas').clientHeight);
await renderedTag(axis, () => all('.quiz-axis-tag').find((tag) => tag.textContent.includes('171,000,000')), 'the typed price');
await twoFrames(); // the resize draws on the frame after it
lines.clear();
one('.quiz-spots').quizRedraw();
await twoFrames();
const pane = axis.getBoundingClientRect();
const bottom = one('.quiz-chart-canvas tr:last-child').getBoundingClientRect().top;
const tags = all('.quiz-axis-tag').map((tag) => ({text: tag.textContent, box: tag.getBoundingClientRect()}));
const seen = () => tags.map(({text, box}) => text + ' ' + Math.round(box.top - pane.top) + '..' + Math.round(box.bottom - pane.top)).join(', ');
for (const text of ['진입 145,500,000', '손절 142,500,000', '1차 148,500,000', '2차 171,000,000', '1']) {
  expect(tags.some((tag) => tag.text === text), 'missing ' + text + ': ' + seen());
}
const references = tags.filter((tag) => tag.text.startsWith('기준가 ')).length;
expect(references >= 1 && references < 8, references + ' reference tags: ' + seen());
for (const [i, a] of tags.entries()) {
  expect(a.box.top >= pane.top && a.box.bottom <= bottom && a.box.left >= pane.left && a.box.right <= pane.right,
    a.text + ' leaves the ' + Math.round(bottom - pane.top) + 'px pane: ' + seen());
  for (const b of tags.slice(i + 1)) {
    expect(!(a.box.left < b.box.right && b.box.left < a.box.right && a.box.top < b.box.bottom && b.box.top < a.box.bottom),
      a.text + ' covers ' + b.text + ': ' + seen());
  }
}
expect(lines.size === 8, 'reference lines ' + Array.from(lines).map(Math.round));
`

// With nothing typed, the folded chart's 92 px pane holds all eight reference
// tags.
const quizProbeSpread = `
const axis = one('.quiz-axis-labels');
const twoFrames = () => renderedTag(axis, () => true, 'two frames');
one('.quiz-step[data-step="1"]').click();
one('.quiz-slot[data-seq="1"] input[name="entry"]').focus();
expect(one('.quiz-chart-canvas').clientHeight === 120, 'chart is not folded: ' + one('.quiz-chart-canvas').clientHeight);
await renderedTag(axis, () => all('.quiz-axis-tag').find((tag) => tag.textContent.includes('11,330')), 'the top price');
await twoFrames(); // the resize draws on the frame after it
one('.quiz-spots').quizRedraw();
await twoFrames();
const pane = axis.getBoundingClientRect();
const bottom = one('.quiz-chart-canvas tr:last-child').getBoundingClientRect().top;
const tags = all('.quiz-axis-tag').map((tag) => ({text: tag.textContent, edge: tag.dataset.edge, box: tag.getBoundingClientRect()}));
const seen = () => tags.map(({text, box}) => text + ' ' + Math.round(box.top - pane.top) + '..' + Math.round(box.bottom - pane.top)).join(', ');
expect(tags.length === 8 && tags.every((tag) => tag.text.startsWith('기준가 ') && !tag.edge), 'tags: ' + seen());
for (const [i, a] of tags.entries()) {
  expect(a.box.top >= pane.top && a.box.bottom <= bottom && a.box.left >= pane.left && a.box.right <= pane.right,
    a.text + ' leaves the ' + Math.round(bottom - pane.top) + 'px pane: ' + seen());
  for (const b of tags.slice(i + 1)) {
    expect(!(a.box.left < b.box.right && b.box.left < a.box.right && a.box.top < b.box.bottom && b.box.top < a.box.bottom),
      a.text + ' covers ' + b.text + ': ' + seen());
  }
}
`

// With the chart held back, the page is read and an answer is saved. The chart
// and its note then arrive without moving the answer card (hk 10243).
const quizProbeHeld = `
const loading = one('.quiz-chart-loading');
expect(shown(loading) && loading.textContent === '차트를 불러오는 중입니다.' && !one('.quiz-chart-canvas canvas'),
  'the chart is not held: ' + loading.textContent);
expect(one('.quiz-chart-canvas').clientHeight === 287, 'canvas is not at its size: ' + one('.quiz-chart-canvas').clientHeight);
const inView = (el) => {
  const box = el.getBoundingClientRect();
  expect(shown(el) && box.top < innerHeight && box.bottom > 0, 'not in view: ' + el.className + ' at ' + box.top);
};
inView(one('.quiz-prompt'));
inView(one('.quiz-slot[data-seq="1"]'));
expect(one('.quiz-slot[data-seq="1"] .quiz-pick-note').textContent === '차트를 기다리는 중입니다.', 'the bar pick does not wait');
one('.quiz-step[data-step="2"]').click();
const slot = one('.quiz-slot[data-seq="2"]');
const price = slot.querySelector('input[name="price"]');
price.value = '92';
price.dispatchEvent(new Event('change', {bubbles: true}));
const status = slot.querySelector('.quiz-save');
await until(() => status.textContent.startsWith('저장됨 '));
expect(!one('.quiz-chart-canvas canvas'), 'the chart arrived before its release');
const card = one('.quiz-items');
const top = () => card.getBoundingClientRect().top + scrollY;
const before = top();
await fetch('/quiz-probe-release');
await chartDrawn();
const note = '빠진 봉을 받아 오는 중입니다.';
await until(() => one('.quiz-chart-note-list').textContent === note);
expect(shown(one('.quiz-chart-notes')), 'the chart note is not shown');
expect(Math.abs(top() - before) <= 1, 'the answer card moved ' + (top() - before) + ' px');
expect(one('.quiz-slot[data-seq="1"] .quiz-pick-note').textContent === '차트에서 봉을 누른 뒤 표시하세요.', 'the bar pick still waits');
expect(price.value.replace(/,/g, '') === '92', 'typed text lost: ' + price.value);
layout();
`

// Capture the quiz chart and its series so the probe can compare against the
// same chart rendered with the library alone.
const quizProbeDatesSetup = `
let quizChart, quizCandles;
const datesDrawn = new Map();
const fillDate = CanvasRenderingContext2D.prototype.fillText;
CanvasRenderingContext2D.prototype.fillText = function (text, x, y, ...max) {
  if (/^\d\d-\d\d \d\d:\d\d$/.test(text) && this.textAlign === 'center') {
    const {actualBoundingBoxLeft, actualBoundingBoxRight} = this.measureText(text);
    const list = datesDrawn.get(this.canvas) || [];
    list.push({text, x, left: x - actualBoundingBoxLeft, right: x + actualBoundingBoxRight});
    datesDrawn.set(this.canvas, list);
  }
  return fillDate.call(this, text, x, y, ...max);
};
Object.defineProperty(window, 'LightweightCharts', {
  configurable: true,
  set(library) {
    const value = {...library, createChart(holder, options) {
      quizChart = library.createChart(holder, options);
      const add = quizChart.addCandlestickSeries.bind(quizChart);
      quizChart.addCandlestickSeries = (options) => (quizCandles = add(options));
      return quizChart;
    }};
    Object.defineProperty(window, 'LightweightCharts', {value, configurable: true});
  },
});
`

const quizProbeDates = `
expect(innerWidth === WIDTH, 'width is ' + innerWidth);
expect(quizCandles, 'quiz candlesticks not captured');
const comparison = document.createElement('div');
comparison.style.position = 'fixed';
comparison.style.right = '100%';
document.body.append(comparison);
const nativeChart = LightweightCharts.createChartEx(comparison,
  new (LightweightCharts.defaultHorzScaleBehavior())(), quizChart.options());
nativeChart.addCandlestickSeries(quizCandles.options()).setData(quizCandles.data());

const datesIn = (chart) => [...datesDrawn.entries()].filter(([canvas]) => chart.chartElement().contains(canvas))
  .flatMap(([, dates]) => dates);
const scale = quizChart.timeScale();
const {from, to} = scale.getVisibleLogicalRange();
const width = scale.width();
async function drawRange(range) {
  datesDrawn.clear();
  for (const chart of [quizChart, nativeChart]) chart.timeScale().setVisibleLogicalRange(range);
  await renderedTag(one('.quiz-axis-labels'), () => true, 'time axis');
}
await drawRange({from: from - 1, to: to - 1});
const initial = datesIn(nativeChart).sort((a, b) => a.x - b.x);
expect(initial.length > 0, 'comparison chart has no dates');

for (const [edge, tick, x] of [['left', initial[0], 8], ['right', initial.at(-1), width - 8]]) {
  const shift = (tick.x - x) / nativeChart.timeScale().options().barSpacing - 1;
  await drawRange({from: from + shift, to: to + shift});
  const original = datesIn(nativeChart);
  const drawn = datesIn(quizChart);
  expect(nativeChart.timeScale().width() === width, 'comparison chart has a different pane width');
  const fits = (date) => date.left >= 0 && date.right <= width;
  expect(original.some((date) => edge === 'left' ? date.left < 0 : date.right > width),
    'comparison chart has no date crossing the ' + edge + ' edge at pane width ' + width);
  const expected = original.filter(fits);
  expect(expected.length > 0, 'comparison chart has no fitting dates near the ' + edge + ' edge');
  expect(drawn.every(fits), 'date crosses the pane edge at width ' + width + ': ' +
    JSON.stringify(drawn.filter((date) => !fits(date))));
  const unique = (dates) => [...new Set(dates.map(({text, x}) => text + '@' + x))].sort().join(',');
  expect(unique(drawn) === unique(expected), 'fitting dates changed near the ' + edge + ' edge' +
    ': ' + unique(drawn) + ' vs ' + unique(expected));
}
`

// The hints stay closed until the reader opens them, send nothing, and are
// folded on a phone while a price is typed.
const quizProbeHints = `
one('.quiz-step[data-step="2"]').click();
const slot = one('.quiz-slot[data-seq="2"]');
const line = slot.querySelector('.quiz-line');
const hints = line.nextElementSibling;
expect(hints.matches('details.quiz-hints') && !hints.open, 'no closed hints under the line');
const summary = hints.querySelector('summary');
const entries = Array.from(hints.querySelectorAll('li'));
expect(line.textContent.length === 300 && summary.textContent === '힌트 보기 (3개)', 'text ' + summary.textContent);
expect(entries.length === 3 && entries.every((li) => !li.checkVisibility()), 'hints are shown before they are asked for');
const send = window.fetch;
const sent = [];
window.fetch = (url, options) => { sent.push(url); return send(url, options); };
summary.click();
await wait();
window.fetch = send;
expect(hints.open && entries.every((li) => li.checkVisibility()), 'hints did not open');
expect(!sent.length, 'opening the hints sent ' + sent);
const inside = () => {
  const card = one('.quiz-items').getBoundingClientRect();
  for (const el of [line, summary, ...entries]) {
    expect(el.getBoundingClientRect().right <= card.right + 0.5 && el.scrollWidth <= el.clientWidth, 'text leaves the card ' + el.tagName);
  }
};
layout();
inside();
expect(summary.getBoundingClientRect().height >= 44, 'summary height ' + summary.getBoundingClientRect().height);
const price = slot.querySelector('input[name="price"]');
price.focus();
await wait();
if (WIDTH < 600) {
  expect(!shown(line) && !shown(hints), 'a typed price does not fold the hints');
} else {
  expect(shown(line) && shown(hints), 'a wide page folded the hints');
}
layout();
price.blur();
await wait();
expect(shown(hints) && hints.open, 'the hints did not come back open');
inside();
`

const quizProbeHintsAfter = `
const blocks = all('.quiz-hints');
expect(blocks.length === 7 && blocks.every((d) => !d.open), 'hint blocks ' + blocks.length);
expect(all('.quiz-item-question').length === 7, 'questions ' + all('.quiz-item-question').length);
for (const block of blocks) block.querySelector('summary').click();
await wait();
for (const block of blocks) {
  expect(block.open && Array.from(block.querySelectorAll('li')).every((li) => li.checkVisibility()), 'hints did not open');
  expect(block.querySelector('summary').getBoundingClientRect().height >= 44, 'summary is short');
  const card = block.closest('.quiz-item');
  for (const el of card.querySelectorAll('.quiz-item-question, li, summary')) {
    expect(el.getBoundingClientRect().right <= card.getBoundingClientRect().right + 0.5 && el.scrollWidth <= el.clientWidth, 'text leaves the card ' + el.tagName);
  }
}
layout();
`

// The list's probes. visible leaves out what a closed details holds.
const quizListBrowserProbe = `
const visible = (el) => el.checkVisibility({visibilityProperty: true}) && el.getClientRects().length > 0;
const rect = (el) => el.getBoundingClientRect();
const card = (id) => one('#quiz-' + id + ' .quiz-list-card');
const button = (id) => card(id).querySelector('.quiz-list-more');
const prompt = (id) => card(id).querySelector('.quiz-list-prompt');
const clipped = (el) => el.scrollHeight > el.clientHeight + 1;
const name = (el) => el.tagName + '.' + el.getAttribute('class') + ' ' + el.textContent.trim().slice(0, 30);
// sized waits for a state the prompt script draws after a frame, and names it
// when it never comes.
async function sized(find, what) {
  const pending = new AbortController();
  const late = fetch('/quiz-probe-frame', {signal: pending.signal}).then(() => {
    throw new Error('timed out waiting for ' + what);
  });
  try {
    await Promise.race([until(find), late]);
  } finally {
    pending.abort();
  }
}
// fits is what holds at any text size: no sideways scroll, nothing outside the
// window, and nothing but a cut prompt spilling its own box.
function fits() {
  expect(innerWidth === WIDTH, 'width is ' + innerWidth);
  expect(document.documentElement.scrollWidth === WIDTH, 'document is ' + document.documentElement.scrollWidth + ' wide');
  for (const el of all('body *').filter(visible)) {
    if (el.closest('svg') && el.tagName !== 'svg') continue;
    if (el.matches('.quiz-list-more-what')) continue; // read out, not shown
    const box = rect(el);
    expect(box.left >= -0.5 && box.right <= WIDTH + 0.5, 'outside the window: ' + name(el) + ' ' + box.left + '..' + box.right);
    if (el.matches('.quiz-list-page main *') && !el.matches('svg, select, input, .quiz-list-go') && getComputedStyle(el).display !== 'inline') {
      expect(el.scrollWidth <= el.clientWidth + 1, 'spills: ' + name(el) + ' ' + el.scrollWidth + ' in ' + el.clientWidth);
    }
  }
}
function layout() {
  fits();
  for (const el of all('a, button, select, input:not([type=hidden]), summary').filter(visible)) {
    expect(rect(el).height >= 44, 'low target ' + name(el) + ' ' + rect(el).height);
    expect(parseFloat(getComputedStyle(el).fontSize) >= 14, 'small control ' + name(el));
  }
  const texts = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  while (texts.nextNode()) {
    const el = texts.currentNode.parentElement;
    if (!texts.currentNode.data.trim() || el.closest('script, option') || !visible(el)) continue;
    expect(parseFloat(getComputedStyle(el).fontSize) >= 14, 'small text ' + name(el));
  }
  expect(all('.quiz-list-go-main, .quiz-list-button-dark').filter(visible).length <= 1, 'two dark buttons');
  const tools = one('.quiz-list-tools');
  if (tools) {
    const inBar = WIDTH >= 1100;
    expect(visible(one('.quiz-list-tools > summary')) !== inBar, 'filter button visibility');
    for (const el of all('.quiz-list-panel select, .quiz-list-jump input')) {
      expect(visible(el) === (inBar || tools.open), 'filter visibility ' + el.name + ', open ' + tools.open);
    }
    if (WIDTH >= 1360) {
      expect(rect(tools).top < rect(one('.quiz-list-tabs')).bottom, 'filters are not on the tab line');
    } else if (inBar) {
      expect(rect(tools).top >= rect(one('.quiz-list-tabs')).bottom, 'filters are not under the tabs');
    }
  }
  for (const item of all('.quiz-list-card').filter(visible)) {
    const [top, info, body, foot] = ['top', 'info', 'body', 'foot'].map((part) => rect(item.querySelector('.quiz-list-' + part)));
    if (WIDTH >= 1100) {
      expect(top.right <= info.left && info.right <= body.left && body.right <= foot.left, 'not four columns: ' + name(item));
    } else {
      expect(top.bottom <= info.top && info.bottom <= body.top && body.bottom <= foot.top, 'not one column: ' + name(item));
    }
  }
}
window.addEventListener('load', async () => {
  try {
    await wait();
    await probe();
    expect(!pageError, pageError);
    report('ok');
  } catch (err) { report(err.message); }
});
`

// The open tab, first as it loads and then with every text doubled.
const quizListProbeOpen = `
window.stage = 'start';
await sized(() => !button(36).hidden, 'the long prompt button');
window.stage = 'shown';
layout();
window.stage = 'layout';
const answered = one('section[aria-labelledby="quiz-list-answered"]');
expect(getComputedStyle(answered).borderTopWidth === '1px', 'no rule over the answered group');
const sizes = all('body *').map((el) => [el, parseFloat(getComputedStyle(el).fontSize)]);
window.stage = 'double';
for (const [el, size] of sizes) el.style.fontSize = 2 * size + 'px';
// Every button at once is the fullest a row can be, whatever has been measured.
for (const more of all('.quiz-list-more')) more.hidden = false;
fits();
for (const el of all('.quiz-list-prompt ~ .quiz-list-price, .quiz-list-meta, .quiz-list-time').filter(visible)) {
  expect(!clipped(el) || getComputedStyle(el).overflow === 'visible', 'cut at 200% ' + name(el));
}
`

const quizListProbePrompts = `
await sized(() => !button(36).hidden, 'the long prompt button');
expect(button(38).hidden && !visible(button(38)), 'a one-line prompt has the button');
expect(!clipped(prompt(38)), 'a one-line prompt is cut');
const long = prompt(36);
const lines = () => long.clientHeight / parseFloat(getComputedStyle(long).lineHeight);
expect(clipped(long) && Math.round(lines()) === 2, 'long prompt is not cut to two lines: ' + lines());
// A click goes to whatever is under the pointer; a link's address is noted and
// not followed.
let followed = [];
document.addEventListener('click', (event) => {
  const link = event.target.closest('a');
  if (link) { followed.push(link.getAttribute('href')); event.preventDefault(); }
});
const press = (el, x = 0.5) => {
  el.scrollIntoView({block: 'center'});
  const box = rect(el);
  document.elementFromPoint(box.left + box.width * x, box.top + box.height / 2).click();
};
const address = location.href;
press(button(36));
expect(button(36).getAttribute('aria-expanded') === 'true', 'aria-expanded ' + button(36).getAttribute('aria-expanded'));
expect(!clipped(long) && lines() > 2 && button(36).textContent.includes('접기'), 'the whole prompt is not shown');
expect(followed.length === 0 && location.href === address, 'the button left the page: ' + followed);
press(button(36));
expect(button(36).getAttribute('aria-expanded') === 'false' && clipped(long), 'the prompt is not cut again');
for (const part of ['.quiz-list-prompt', '.quiz-list-meta', '.quiz-list-number', '.quiz-list-status']) {
  followed = [];
  press(card(36).querySelector(part), 0.1);
  expect(followed.join() === '/quiz/36', part + ' opens ' + followed);
}
// A narrower list is measured again: the one-line prompt gains its button, an
// expanded one stays open, and widening takes the button back. A timer before
// each change lets the frame that measured the last one end.
press(button(36));
await wait();
const rows = one('.quiz-list-rows');
// Leave the prompt about 20px, so it wraps past two lines in any font: from
// 1100px the other columns, gaps and padding take 718px, or 784px from 1360px.
rows.style.width = WIDTH >= 1360 ? '806px' : WIDTH >= 1100 ? '740px' : '46px';
await sized(() => !button(38).hidden, 'a button on the narrowed one-line prompt');
await wait();
expect(clipped(prompt(38)), 'the narrowed prompt is not cut');
expect(button(36).getAttribute('aria-expanded') === 'true' && !clipped(long), 'the width change closed the prompt');
rows.style.width = '';
await sized(() => button(38).hidden, 'the button to leave the widened prompt');
`

const quizListProbeReplaced = `
let followed = [];
document.addEventListener('click', (event) => {
  const link = event.target.closest('a');
  if (link) { followed.push(link.getAttribute('href')); event.preventDefault(); }
});
const press = (el) => {
  el.scrollIntoView({block: 'center'});
  const box = rect(el);
  document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2).click();
};
press(card(6).querySelector('.quiz-list-archive a'));
expect(followed.join() === '/quiz/38', 'the replacing question link opens ' + followed);
followed = [];
press(card(6).querySelector('.quiz-list-meta'));
expect(followed.join() === '/quiz/6', 'the card opens ' + followed);
`

// "더 보기" lands on the first row it added, under its cut prompts.
const quizListProbeAnchor = `
await sized(() => !button(36).hidden, 'the long prompt button');
await wait();
const box = rect(one('#quiz-9'));
expect(box.top >= 0 && box.bottom <= innerHeight, 'the anchored row is at ' + box.top);
`

const quizListProbeNoScript = `
layout();
expect(all('.quiz-list-more').length === 22 && !all('.quiz-list-more').some(visible), 'a prompt button shows without script');
expect(!all('.quiz-list-prompt').some(clipped), 'a prompt is cut without script');
`

// The drill's probes use the list's visible, rect, name and sized.
const quizDrillProbeHelpers = `
const cardsSelector = '.quiz-drill-card, .quiz-list-card, .quiz-drill-rows a, .quiz-drill-boxes a, .quiz-list-empty, .quiz-drill-title';
// unseen holds the words a chevron stands for: read out, not shown.
const unseen = (el) => {
  const words = el.closest('.quiz-list-more-what, .quiz-drill-words');
  return words !== null && getComputedStyle(words).clipPath !== 'none';
};
// drillFits is what holds at any text size: no sideways scroll, nothing outside
// the window, and nothing but a cut prompt spilling its own box.
function drillFits() {
  expect(innerWidth === WIDTH, 'width is ' + innerWidth);
  expect(document.documentElement.scrollWidth === WIDTH, 'document is ' + document.documentElement.scrollWidth + ' wide');
  for (const el of all('body *').filter(visible)) {
    if ((el.closest('svg') && el.tagName !== 'svg') || unseen(el)) continue;
    const box = rect(el);
    expect(box.left >= -0.5 && box.right <= WIDTH + 0.5, 'outside the window: ' + name(el) + ' ' + box.left + '..' + box.right);
    if (el.matches('main *') && !el.matches('svg, a.quiz-list-go, .quiz-list-prompt') && getComputedStyle(el).display !== 'inline') {
      expect(el.scrollWidth <= el.clientWidth + 1, 'spills: ' + name(el) + ' ' + el.scrollWidth + ' in ' + el.clientWidth);
    }
  }
}
// apart expects every piece of text inside its card and none over another. A
// cut prompt's lines count only as far as its box.
function apart() {
  const boxes = [];
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  while (walker.nextNode()) {
    const node = walker.currentNode, el = node.parentElement;
    if (!node.data.trim() || el.closest('script') || !visible(el) || unseen(el)) continue;
    const range = document.createRange();
    range.selectNodeContents(node);
    const cut = el.closest('.quiz-list-prompt');
    for (const line of range.getClientRects()) {
      let {left, right, top, bottom} = line;
      if (cut) { top = Math.max(top, rect(cut).top); bottom = Math.min(bottom, rect(cut).bottom); }
      if (right - left < 1 || bottom - top < 1) continue;
      const what = node.data.trim().slice(0, 20);
      const card = el.closest(cardsSelector);
      if (card) {
        const box = rect(card);
        expect(left >= box.left - 0.5 && right <= box.right + 0.5 && top >= box.top - 0.5 && bottom <= box.bottom + 0.5,
          'text leaves its card: ' + what);
      }
      for (const other of boxes) {
        if (other.node === node) continue;
        expect(!(left < other.right - 1 && other.left < right - 1 && top < other.bottom - 1.5 && other.top < bottom - 1.5),
          'text over text: ' + what + ' and ' + other.what);
      }
      boxes.push({node, what, left, right, top, bottom});
    }
  }
}
function drillLayout() {
  drillFits();
  apart();
  for (const el of all('a, button, summary').filter(visible)) {
    expect(rect(el).height >= 44, 'low target ' + name(el) + ' ' + rect(el).height);
  }
  const texts = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  while (texts.nextNode()) {
    const el = texts.currentNode.parentElement;
    if (!texts.currentNode.data.trim() || el.closest('script') || !visible(el)) continue;
    expect(parseFloat(getComputedStyle(el).fontSize) >= 14, 'small text ' + name(el));
  }
  expect(all('.quiz-list-go-main').filter(visible).length <= 1, 'two dark buttons');
  const part = (card, selector) => { const el = card.querySelector(selector); return el && visible(el) ? rect(el) : null; };
  for (const card of all('.quiz-drill-card')) {
    const [title, todo, counts, next, go] = ['.quiz-drill-name', '.quiz-drill-todo', '.quiz-drill-counts', '.quiz-drill-next', '.quiz-list-go']
      .map((selector) => part(card, selector));
    const now = card.classList.contains('quiz-list-next');
    expect(go, 'no action on ' + name(card));
    if (WIDTH >= 1100) {
      expect(title.right <= todo.left && todo.right <= counts.left && counts.right <= (next ?? go).left && (!next || next.right <= go.left),
        'not columns: ' + name(card));
    } else {
      expect(counts.top >= title.bottom - 1 && counts.top >= todo.bottom - 1, 'counts are not under the name: ' + name(card));
      expect(!next === !(now && card.textContent.includes('다음: ')), 'next step shown: ' + name(card));
      expect(now ? go.top >= counts.bottom && go.height >= 48 : go.bottom <= counts.top + 1, 'action place: ' + name(card));
    }
  }
  for (const item of all('.quiz-list-card')) {
    const [top, info, body, foot] = ['top', 'info', 'body', 'foot'].map((p) => rect(item.querySelector('.quiz-list-' + p)));
    if (WIDTH >= 1100) {
      expect(top.right <= info.left && info.right <= body.left && body.right <= foot.left, 'not four columns: ' + name(item));
    } else {
      expect(top.bottom <= info.top && info.bottom <= body.top && body.bottom <= foot.top, 'not one column: ' + name(item));
    }
  }
  for (const link of all('.quiz-drill-pager .quiz-list-button')) {
    const box = rect(link), pager = rect(one('.quiz-drill-pager'));
    expect(box.height >= 48, 'low page link ' + box.height);
    if (WIDTH < 1100) {
      const links = all('.quiz-drill-pager .quiz-list-button').length;
      expect(Math.abs(box.width - (pager.width - (links - 1) * 8) / links) < 1, 'page link is ' + box.width + ' of ' + pager.width);
    }
  }
}
// followed notes the addresses of pressed links, which are not followed.
function noted() {
  const followed = [];
  document.addEventListener('click', (event) => {
    const link = event.target.closest('a');
    if (link) { followed.push(link.getAttribute('href')); event.preventDefault(); }
  });
  return followed;
}
// pressAway presses a card's own padding, at two corners, where no text is.
function pressAway(card, followed, want) {
  card.scrollIntoView({block: 'center'});
  const box = rect(card);
  for (const [x, y] of [[box.right - 8, box.top + 6], [box.left + 8, box.bottom - 6]]) {
    followed.length = 0;
    document.elementFromPoint(x, y).click();
    expect(followed.join() === want, name(card) + ' opens ' + followed + ', want ' + want);
  }
}
`

// Every text twice its size, as the root's font size doubled asks: the page's
// sizes are the list's, set in pixels, so each is doubled too.
const quizDrillProbeDouble = `
await sized(() => !one('main') || !all('.quiz-list-more').length || all('.quiz-list-more').some((b) => !b.hidden), 'the prompt buttons');
const sizes = all('body *').map((el) => [el, parseFloat(getComputedStyle(el).fontSize)]);
document.documentElement.style.fontSize = '200%';
for (const [el, size] of sizes) el.style.fontSize = 2 * size + 'px';
await wait();
drillFits();
apart();
`

const quizDrillProbeCards = `
const followed = noted();
const address = (concept) => '/quiz/drill?concept=' + concept;
const card = (selector, concept) => one(selector + '[href="' + address(concept) + '"]');
pressAway(card('.quiz-drill-card', 'market_structure'), followed, address('market_structure'));
pressAway(card('.quiz-drill-card', 'support_resistance'), followed, address('support_resistance'));
pressAway(card('.quiz-drill-rows a', 'basics'), followed, address('basics'));
pressAway(card('.quiz-drill-boxes a', 'channel'), followed, address('channel'));
`

const quizDrillProbeQuestion = `
const item = (id) => one('#quiz-' + id + ' .quiz-list-card');
const button = (id) => item(id).querySelector('.quiz-list-more');
const prompt = (id) => item(id).querySelector('.quiz-list-prompt');
const clipped = (el) => el.scrollHeight > el.clientHeight + 1;
await sized(() => !button(40).hidden && !button(41).hidden, 'the long prompt buttons');
expect(button(42).hidden && !visible(button(42)), 'a one-line prompt has the button');
const followed = noted();
pressAway(item(40), followed, '/quiz/40');
pressAway(item(41), followed, '/quiz/41');
const long = prompt(41);
const lines = () => long.clientHeight / parseFloat(getComputedStyle(long).lineHeight);
expect(clipped(long) && Math.round(lines()) === 2, 'long prompt is not cut to two lines: ' + lines());
followed.length = 0;
const here = location.href;
button(41).scrollIntoView({block: 'center'});
const box = rect(button(41));
document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2).click();
expect(button(41).getAttribute('aria-expanded') === 'true' && button(41).textContent.includes('접기'), 'the button did not open');
expect(!clipped(long) && lines() > 2, 'the whole prompt is not shown');
expect(followed.length === 0 && location.href === here, 'the button left the page: ' + followed);
`

// The next page, then the browser's back, as real navigations. No one document
// sees all three loads, so the last page sends its result.
func runQuizDrillBackProbe(t *testing.T, chrome string, store QuizStore, path string, width, height int) {
	t.Helper()
	h, err := New(&fixture{}, WithQuiz(store))
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(auth.WithIdentity(r.Context(), quizOperator))
		switch r.URL.Path {
		case "/quiz-probe.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, quizProbeHelpers+"\nconst WIDTH = "+strconv.Itoa(width)+";"+quizDrillProbeBack)
		case "/quiz-probe-result":
			select {
			case result <- r.URL.Query().Get("result"):
			default:
			}
			w.WriteHeader(http.StatusNoContent)
		case "/quiz/drill":
			page := httptest.NewRecorder()
			h.ServeHTTP(page, r)
			for name, values := range page.Header() {
				w.Header()[name] = values
			}
			_, _ = io.WriteString(w, strings.Replace(page.Body.String(), "<head>", `<head><script src="/quiz-probe.js"></script>`, 1))
		default:
			h.ServeHTTP(w, r)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	browser := openBrowserPage(ctx, t, chrome, server.URL+path, width, height, "--hide-scrollbars")
	defer browser.close()
	select {
	case got := <-result:
		if got != "ok" {
			t.Fatalf("browser probe failed: %s", got)
		}
	case <-ctx.Done():
		t.Fatal("browser probe sent no result")
	}
}

// Three page loads run this: page one, the next page, and page one again
// through the browser's back.
const quizDrillProbeBack = `
const send = (result) => fetch('/quiz-probe-result?result=' + encodeURIComponent(result));
function step() {
  const stage = sessionStorage.getItem('drill-stage') || 'first';
  const rows = all('.quiz-list-rows > li[id]').map((li) => li.id).join();
  const shows = (ids, search) => expect(innerWidth === WIDTH && rows === ids && location.search === search,
    stage + ' load shows ' + rows + ' at ' + location.search + ', width ' + innerWidth);
  if (stage === 'next') {
    shows('quiz-43', '?concept=market_structure&page=2');
    sessionStorage.setItem('drill-stage', 'back');
    history.back();
    return;
  }
  shows('quiz-40,quiz-41,quiz-42', '?concept=market_structure');
  if (stage === 'back') return send('ok');
  sessionStorage.setItem('drill-stage', 'next');
  one('.quiz-drill-next-page').click();
}
// pageshow also fires for a page the back button brings back from memory.
window.addEventListener('pageshow', () => {
  try { step(); } catch (err) { send(err.message); }
});
`

// quizLayersFixture is an answer of the layers endpoint with prices inside the
// range of quizBrowserBars. One line starts left of the view and one before the
// first loaded bar.
func quizLayersFixture() string {
	at := func(hours int) int64 { return quizCutoff.Add(-time.Duration(hours) * time.Hour).Unix() }
	reply := quizLayersReply{Layers: quizLayers{
		Structure: []quizLevelLayer{
			{Label: "직전 고점", Price: "112", T: at(20)}, {Label: "고점", Price: "109", T: at(150)},
			{Label: "직전 저점", Price: "96", T: at(30)}, {Label: "저점", Price: "99", T: at(10000)},
		},
		Neckline: []quizLevelLayer{{Label: "넥라인", Price: "106", T: at(70)}, {Label: "넥라인", Price: "103", T: at(45)}},
		OB:       []quizBlockLayer{{Label: "오더 블록", Side: "bull", Top: "101.5", Bottom: "98", T: at(55)}},
		Confirm:  []quizConfirmLayer{{Label: "확인선", Price: "110"}},
	}}
	out, err := json.Marshal(reply)
	if err != nil {
		panic(err)
	}
	return string(out)
}

// The four chips stand in one row under the chart and draw their lists on the
// real canvas, with no tag over another; on a phone they and the rule cards
// leave while a price is typed, and what is on stays drawn (hk 10755).
const quizProbeLayers = `
let requests = 0;
const realFetch = window.fetch;
window.fetch = (url, options) => {
  if (String(url).includes('/layers')) requests++;
  return realFetch(url, options);
};
const written = [];
const fill = CanvasRenderingContext2D.prototype.fillText;
CanvasRenderingContext2D.prototype.fillText = function (text, x, y, ...max) {
  const tag = ['직전 고점 112', '고점 109', '직전 저점 96', '저점 99', '넥라인', '오더 블록', '확인선'].includes(String(text));
  if (tag) {
    const width = Math.min(this.measureText(text).width, max[0] ?? Infinity);
    written.push({text, left: x, right: x + width, top: y - 7, bottom: y + 7, font: this.font,
      width: this.canvas.clientWidth, height: this.canvas.clientHeight});
  }
  return fill.call(this, text, x, y, ...max);
};
const axis = one('.quiz-axis-labels');
const twoFrames = () => renderedTag(axis, () => true, 'two frames');
async function drawnTags() {
  await twoFrames();
  written.length = 0;
  one('.quiz-spots').quizRedraw();
  await twoFrames();
  return [...new Map(written.map((tag) => [tag.text + ' ' + tag.top, tag])).values()];
}
const chips = all('.quiz-layer');
expect(chips.map((c) => c.textContent).join() === '구조,넥라인,오더 블록,확인선', 'chips ' + chips.map((c) => c.textContent));
expect(chips.every((c) => c.getAttribute('aria-pressed') === 'false') && requests === 0, 'on or asked at load');
const columns = () => {
  const boxes = chips.map((c) => c.getBoundingClientRect());
  expect(boxes.every((b) => b.height >= 44 && Math.abs(b.top - boxes[0].top) < 1 && Math.abs(b.width - boxes[0].width) < 1),
    'chips are not one row of equal columns at least 44px high: ' + boxes.map((b) => [b.top, b.width, b.height].join('x')));
  expect(boxes.every((b, i) => i === 0 || b.left >= boxes[i - 1].right), 'chips overlap');
  expect(chips.every((c) => c.scrollWidth <= c.clientWidth), 'a chip text is clipped');
  expect(boxes[0].top >= one('.quiz-chart-stage').getBoundingClientRect().bottom, 'chips are not under the chart');
};
columns();
const rules = one('.quiz-rules');
expect(!rules.open && one('.quiz-rules summary').getBoundingClientRect().height >= 44, 'rule cards');
expect(rules.getBoundingClientRect().top >= one('.quiz-chart-foot').getBoundingClientRect().bottom, 'cards are not after the chart');
rules.open = true;
for (const el of all('.quiz-rule h2, .quiz-rule p')) {
  expect(shown(el) && parseFloat(getComputedStyle(el).fontSize) >= 14, 'small card text ' + el.textContent);
}
layout();
rules.open = false;

chips.forEach((c) => c.click());
await until(() => one('.quiz-layer-status').hidden && chips.every((c) => c.getAttribute('aria-pressed') === 'true'));
expect(requests === 1, 'requests ' + requests);
columns();
layout();
expect(chips.every((c) => getComputedStyle(c).fontSize === '13px' && getComputedStyle(c).fontWeight === '700'), 'on state');
const check = async (least) => {
  const drawn = await drawnTags();
  const names = drawn.map((t) => t.text);
  expect(least.every((name) => names.includes(name)), 'tags drawn: ' + names.join(', '));
  for (const [i, a] of drawn.entries()) {
    expect(a.left >= 0 && a.right <= a.width && a.top >= 0 && a.bottom <= a.height && parseFloat(a.font) >= 11,
      a.text + ' leaves the ' + a.width + 'x' + a.height + ' pane or is small: ' + [a.left, a.top, a.right, a.bottom, a.font]);
    for (const b of drawn.slice(i + 1)) {
      expect(!(a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom), a.text + ' covers ' + b.text);
    }
  }
  return drawn;
};
const open = await check(['직전 고점 112', '고점 109', '직전 저점 96', '저점 99', '넥라인', '오더 블록', '확인선']);
// From left of the view, and from before the first bar, a tag stands at the edge.
for (const name of ['고점 109', '저점 99']) {
  expect(open.find((t) => t.text === name).left === 3, name + ' is not at the left edge: ' + open.find((t) => t.text === name).left);
}

one('.quiz-step[data-step="2"]').click();
const price = one('.quiz-slot[data-seq="2"] input[name="price"]');
const status = one('.quiz-layer-status');
status.textContent = '상태 줄';
status.hidden = false;
price.focus();
await wait();
for (const sel of ['.quiz-layers', '.quiz-layer-status', '.quiz-rules']) {
  expect(shown(one(sel)) === (WIDTH >= 600), sel + ' while a price is typed: shown ' + shown(one(sel)));
}
if (WIDTH < 600) {
  expect(one('.quiz-chart-canvas').clientHeight === 120, 'chart is not folded');
  await twoFrames();
  await check(['확인선']); // what is on stays drawn
}
expect(document.documentElement.scrollWidth <= WIDTH, 'sideways scroll while typing');
price.blur();
await wait();
for (const sel of ['.quiz-layers', '.quiz-rules']) expect(shown(one(sel)), sel + ' does not come back');
expect(chips.every((c) => c.getAttribute('aria-pressed') === 'true'), 'a chip went off');
`
