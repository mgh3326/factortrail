package board

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// emptyTailBars are daily bars stored up to storedTo: the rest arrive with a
// fill, as on a question's first open.
type emptyTailBars struct{ storedTo time.Time }

func (b emptyTailBars) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	var out chartapi.Response
	for at := q.From; at.Before(q.To); at = at.Add(24 * time.Hour) {
		if q.NoFill && !at.Before(b.storedTo) {
			out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: chartapi.StatusNotCollected})
			continue
		}
		out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: chartapi.StatusConfirmed,
			Bar: &chartapi.Bar{Open: "100", Close: "101", Low: "99", High: "102", Volume: "1"}})
	}
	return out, nil
}

// quizPageProbe keeps the page's chart and the times it showed when the fill
// arrived, before the redraw.
const quizPageProbe = `
let library;
Object.defineProperty(window, 'LightweightCharts', {configurable: true, get: () => library, set: (real) => {
  library = {...real, createChart: (...args) => (window.probeChart = real.createChart(...args))};
}});
window.probeView = () => {
  const range = window.probeChart?.timeScale().getVisibleRange();
  return range ? [range.from, range.to] : null;
};
const realFetch = window.fetch;
window.fetch = async (url, options) => {
  const response = await realFetch(url, options);
  if (String(url).includes('/chart?')) {
    if (String(url).includes('fill=1')) window.beforeFill = window.probeView();
    const reply = await response.clone().json();
    if (!reply.missing) setTimeout(() => { window.settled = true; }, 200);
  }
  return response;
};
`

// quizPagesServer serves h with the probe on every page.
func quizPagesServer(h http.Handler) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(auth.WithIdentity(r.Context(), quizOperator))
		switch {
		case r.URL.Path == "/quiz-probe.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, quizPageProbe)
		case strings.HasPrefix(r.URL.Path, "/assets/") || strings.HasSuffix(r.URL.Path, "/chart"):
			// A fill takes a while, so the stored draw is on screen first.
			if r.URL.Query().Get("fill") == "1" {
				time.Sleep(300 * time.Millisecond)
			}
			h.ServeHTTP(w, r)
		default:
			page := httptest.NewRecorder()
			h.ServeHTTP(page, r)
			for name, values := range page.Header() {
				w.Header()[name] = values
			}
			w.WriteHeader(page.Code)
			_, _ = io.WriteString(w, strings.Replace(page.Body.String(), "<head>", `<head><script src="/quiz-probe.js"></script>`, 1))
		}
	}))
}

// The chart of the question on the page shows that question's focus, however it
// was opened (hk 11287).
func runQuizNavigationCases(t *testing.T, chrome string) {
	day := func(month time.Month, d int) time.Time { return time.Date(2026, month, d, 0, 0, 0, 0, time.UTC) }
	question := func(id int64, prompt string, from time.Time) predictions.QuizDetail {
		d := setQuestion(id, prompt, "r")
		d.Question.TF, d.Question.Symbol = "1d", "BINANCE:BTCUSDT"
		d.Items[0].Focus = &predictions.QuizFocus{From: from, Until: from.AddDate(0, 0, 5)}
		return d
	}
	first, second := day(2, 10), day(5, 12)
	focus := map[string]time.Time{"/quiz/11": first, "/quiz/12": second}
	store := setStore{details: []predictions.QuizDetail{question(11, "연습 1/2", first), question(12, "연습 2/2", second)}}
	// Both focus ranges are in the slots not stored yet.
	h, err := New(&fixture{}, WithQuiz(store), WithQuizBars(emptyTailBars{day(1, 1)}))
	if err != nil {
		t.Fatal(err)
	}
	server := quizPagesServer(h)
	defer server.Close()

	click := func(selector string) string { return "document.querySelector('" + selector + "').click()" }
	steps := []struct{ name, do, path string }{
		{"list A", click(`a.quiz-list-go[href="/quiz/11"]`), "/quiz/11"},
		{"to the list", "location.assign('/quiz')", "/quiz"},
		{"list B", click(`a.quiz-list-go[href="/quiz/12"]`), "/quiz/12"},
		{"previous to A", click("a.quiz-set-previous"), "/quiz/11"},
		{"next to B", click("a.quiz-set-next"), "/quiz/12"},
		{"back to A", "history.back()", "/quiz/11"},
		{"forward to B", "history.forward()", "/quiz/12"},
		{"direct A", "location.assign('/quiz/11')", "/quiz/11"},
	}
	for _, size := range []struct{ width, height int }{{390, 844}, {1440, 900}} {
		t.Run(strconv.Itoa(size.width), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			page := openBrowserPage(ctx, t, chrome, server.URL+"/quiz", size.width, size.height, "--hide-scrollbars")
			defer page.close()
			page.dom("document.querySelector('a.quiz-list-go')")
			for _, step := range steps {
				var ignored any
				if err := page.evaluate(time.Now().Add(5*time.Second), step.do+", true", &ignored); err != nil {
					t.Fatalf("%s: %v", step.name, err)
				}
				done := "location.pathname === '" + step.path + "' && document.readyState === 'complete'"
				if step.path != "/quiz" {
					done += " && window.settled"
				}
				page.dom(done)
				var got struct {
					Path             string
					Settled          bool
					BeforeFill, View []int64
				}
				if err := page.evaluate(time.Now().Add(5*time.Second),
					"({Path: location.pathname, Settled: !!window.settled, BeforeFill: window.beforeFill ?? null, View: window.probeView?.() ?? null})", &got); err != nil {
					t.Fatalf("%s: %v", step.name, err)
				}
				if got.Path != step.path {
					t.Fatalf("%s: at %s, want %s", step.name, got.Path, step.path)
				}
				if step.path == "/quiz" {
					continue
				}
				if !got.Settled {
					t.Fatalf("%s: the chart did not settle", step.name)
				}
				for when, view := range map[string][]int64{"before the fill": got.BeforeFill, "after the fill": got.View} {
					if len(view) != 2 {
						t.Fatalf("%s %s: no visible range", step.name, when)
					}
					from, to := time.Unix(view[0], 0).UTC(), time.Unix(view[1], 0).UTC()
					for path, start := range focus {
						last := start.AddDate(0, 0, 4)
						covers, overlaps := !from.After(start) && !to.Before(last), !from.After(last) && !to.Before(start)
						if path == step.path && !covers {
							t.Errorf("%s %s: shows %s..%s, which lacks its focus %s..%s", step.name, when,
								from.Format(time.DateOnly), to.Format(time.DateOnly), start.Format(time.DateOnly), last.Format(time.DateOnly))
						}
						if path != step.path && overlaps {
							t.Errorf("%s %s: shows %s..%s, bars of the other question", step.name, when,
								from.Format(time.DateOnly), to.Format(time.DateOnly))
						}
					}
				}
			}
		})
	}
}

// quizKindSet is an identify, a number and an outcome_guess question of one set,
// the last still waiting for its outcome.
func quizKindSet() setStore {
	all := quizAllKinds()
	question := func(id int64, prompt string, item predictions.QuizItemRow) predictions.QuizDetail {
		d := setQuestion(id, prompt, "r")
		item.Seq = 1
		d.Items = []predictions.QuizItemRow{item}
		return d
	}
	identify := question(21, "첫 연습 1/3 · 구간 찾기 (BTC, 12월 28일 09:00 기준)", all.Items[0])
	reason := "직전 저점 아래로 꼬리를 낸 뒤 위에서 마감했습니다."
	identify.Answers = []predictions.QuizAnswerRow{{ItemSeq: 1, CreatedAt: quizCutoff, Rationale: &reason,
		Answer: json.RawMessage(`{"concept":"order_block","anchors":[{"bar_open_at":"` + quizAt(5) + `","price":"101"}]}`)}}
	number := question(22, "첫 연습 2/3 · 손익비 계산", predictions.QuizItemRow{Kind: predictions.QuizNumber, Concept: "risk_reward",
		AnswerKey: json.RawMessage(`{"field":"r","value":"2","tolerance_pct":"0.5"}`)})
	guess := question(23, "첫 연습 3/3 · 흐름 예상", all.Items[6])
	guess.Question.Mode, guess.Question.OutcomeUntil = predictions.QuizLive, time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	return setStore{details: []predictions.QuizDetail{identify, number, guess}}
}

const quizKindProbe = `(() => {
  const wide = [...document.querySelectorAll('main *')].filter((el) => el.getClientRects().length &&
    el.getBoundingClientRect().right > innerWidth + 0.5 && !el.closest('.quiz-chart-stage, .sr-only')).map((el) => el.className || el.tagName);
  const targets = [...document.querySelectorAll('.quiz-answer :is(input:not([type="hidden"], [type="radio"], [type="checkbox"]), select, textarea, button, summary, label.quiz-option), .quiz-set-nav a, .quiz-bar button')]
    .filter((el) => el.getClientRects().length);
  return {
    width: innerWidth, scroll: document.documentElement.scrollWidth, wide: wide.slice(0, 5),
    targets: targets.length, reason: !!document.querySelector('.quiz-answer textarea[name="rationale"]')?.getClientRects().length,
    low: targets.filter((el) => el.getBoundingClientRect().height < 43.5).map((el) => (el.name || el.className || el.tagName) + ' ' + el.getBoundingClientRect().height),
  };
})()`

// openQuizKind loads question id of quizKindSet with its chart drawn.
func openQuizKind(ctx context.Context, t *testing.T, chrome, server string, id int64, width, height int) *browserPage {
	t.Helper()
	page := openBrowserPage(ctx, t, chrome, fmt.Sprintf("%s/quiz/%d", server, id), width, height, "--hide-scrollbars")
	page.dom("window.settled")
	return page
}

func runQuizKindLayoutCases(t *testing.T, chrome string) {
	h, err := New(&fixture{}, WithQuiz(quizKindSet()), WithQuizBars(quizBrowserBars{}))
	if err != nil {
		t.Fatal(err)
	}
	server := quizPagesServer(h)
	defer server.Close()
	for _, size := range []struct{ width, height int }{{390, 844}, {1440, 900}} {
		for id, kind := range map[int64]string{21: "identify", 22: "number", 23: "outcome_guess"} {
			t.Run(strconv.Itoa(size.width)+"/"+kind, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				page := openQuizKind(ctx, t, chrome, server.URL, id, size.width, size.height)
				defer page.close()
				var got struct {
					Width, Scroll, Targets int
					Reason                 bool
					Wide, Low              []string
				}
				if err := page.evaluate(time.Now().Add(5*time.Second), quizKindProbe, &got); err != nil {
					t.Fatal(err)
				}
				if got.Width != size.width || got.Scroll > size.width || len(got.Wide) > 0 {
					t.Errorf("width %d, scroll width %d, past the edge: %v", got.Width, got.Scroll, got.Wide)
				}
				if got.Targets < 3 || !got.Reason || len(got.Low) > 0 {
					t.Errorf("targets %d, reason box %v, under 44px: %v", got.Targets, got.Reason, got.Low)
				}
			})
		}
	}
}
