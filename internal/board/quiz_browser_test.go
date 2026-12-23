package board

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// The question page at a phone's and a desktop's width, before and after the
// reveal (hk 10041).
func TestQuizQuestionPageInBrowser(t *testing.T) {
	chrome := testBrowser(t)
	for _, size := range []struct{ width, height int }{{360, 740}, {390, 844}, {1440, 900}} {
		for name, probe := range map[string]string{"before": quizProbeBefore, "after": quizProbeAfter} {
			t.Run(strconv.Itoa(size.width)+"/"+name, func(t *testing.T) {
				store := &sheetStore{detail: quizAllKinds()}
				if name == "after" {
					store.detail = revealed(store.detail)
					store.detail.Answers = []predictions.QuizAnswerRow{{
						ID: 1, QuestionID: 9, ItemSeq: 3, AnsweredBy: predictions.AnsweredByOperator, CreatedAt: quizCutoff,
						Answer: json.RawMessage(`{"entry":"103","stop":"96","tp1":"123","tp2":"138","decision":"enter"}`),
					}}
				}
				h, err := New(&fixture{}, WithQuiz(store), WithQuizBars(quizBrowserBars{}))
				if err != nil {
					t.Fatal(err)
				}
				runQuizBrowserProbe(t, chrome, h, size.width, size.height, probe)
			})
		}
	}
}

// Use plausible OHLC ranges so the evidence and key prices are visible
// together in the real browser.
type quizBrowserBars struct{}

func (quizBrowserBars) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	var out chartapi.Response
	for at := q.From; at.Before(q.To); at = at.Add(time.Minute) {
		hour := int(at.Unix() / 3600)
		level := 95 + hour%17
		open, close := level, level+2
		if hour%3 == 0 {
			open, close = close, open
		}
		out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: chartapi.StatusConfirmed, Bar: &chartapi.Bar{
			Open: strconv.Itoa(open), Close: strconv.Itoa(close), Low: strconv.Itoa(level - 1), High: strconv.Itoa(level + 3), Volume: "1",
		}})
	}
	return out, nil
}

func runQuizBrowserProbe(t *testing.T, chrome string, h http.Handler, width, height int, probe string) {
	t.Helper()
	script := quizBrowserProbe + "\nconst WIDTH = " + strconv.Itoa(width) + ";\nasync function probe() {" + probe + "}"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(auth.WithIdentity(r.Context(), quizOperator))
		switch r.URL.Path {
		case "/quiz-probe.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, script)
		case "/quiz-probe-frame":
			// A pending local request gives headless Chrome's compositor
			// wall time even when --virtual-time-budget advances JS timers.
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
	cmd := exec.CommandContext(ctx, chrome, "--headless", "--no-first-run", "--disable-gpu", "--hide-scrollbars",
		"--user-data-dir="+filepath.Join(t.TempDir(), "chrome"), "--window-size="+strconv.Itoa(width)+","+strconv.Itoa(height),
		"--virtual-time-budget=6000", "--dump-dom", server.URL+"/quiz/9")
	dom, err := cmd.Output()
	if err != nil {
		t.Fatalf("headless browser: %v", err)
	}
	match := regexp.MustCompile(`data-quiz-probe="([^"]+)"`).FindSubmatch(dom)
	if len(match) != 2 || string(match[1]) != "ok" {
		t.Fatalf("browser probe failed: %q", match)
	}
}

const quizBrowserProbe = `
const report = (result) => { document.documentElement.dataset.quizProbe = result; };
const expect = (condition, message) => { if (!condition) throw new Error(message); };
const wait = () => new Promise((resolve) => setTimeout(resolve, 80));
const one = (selector) => document.querySelector(selector);
const all = (selector) => Array.from(document.querySelectorAll(selector));
const shown = (el) => el.getClientRects().length > 0 && getComputedStyle(el).visibility !== 'hidden';
// The chart creates price tags in its animation-frame callback, and redraws
// after the fold resizes it. Wait for the tag, then two frames more, and look
// it up again, while the local request bounds the wait in wall time.
async function renderedPrice(axis, price) {
  const find = () => Array.from(axis.querySelectorAll('.quiz-axis-tag'))
    .find((tag) => tag.textContent.includes(price));
  const frame = () => new Promise((resolve) => requestAnimationFrame(resolve));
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
  };
  try {
    await Promise.race([redrawn(), fetch('/quiz-probe-frame', {signal: pending.signal})]);
    return find();
  } finally {
    observer?.disconnect();
    pending.abort();
  }
}
let pageError;
window.addEventListener('error', ({message}) => { pageError = message; });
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
  const height = WIDTH < 600 ? 188 : WIDTH >= 1000 ? 520 : 360;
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
    await wait();
    expect(!pageError, pageError);
    await probe();
    expect(!pageError, pageError);
    report('ok');
  } catch (err) { report(err.message); }
});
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
const label = await renderedPrice(axis, '158,500,000');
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

const quizProbeAfter = `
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
