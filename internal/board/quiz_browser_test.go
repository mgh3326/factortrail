package board

import (
	"context"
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
)

// The question page at a phone's and a desktop's width, before and after the
// reveal (hk 10041).
func TestQuizQuestionPageInBrowser(t *testing.T) {
	chrome := testBrowser(t)
	for _, size := range []struct{ width, height int }{{360, 780}, {390, 844}, {1440, 900}} {
		for name, probe := range map[string]string{"before": quizProbeBefore, "after": quizProbeAfter} {
			t.Run(strconv.Itoa(size.width)+"/"+name, func(t *testing.T) {
				store := &sheetStore{detail: quizAllKinds()}
				if name == "after" {
					store.detail = revealed(store.detail)
				}
				h, err := New(&fixture{}, WithQuiz(store), WithQuizBars(&quizBarSource{}))
				if err != nil {
					t.Fatal(err)
				}
				runQuizBrowserProbe(t, chrome, h, size.width, size.height, probe)
			})
		}
	}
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
entry.focus(); entry.value = '92222'; entry.blur();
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
