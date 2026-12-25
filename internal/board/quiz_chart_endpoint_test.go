package board

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// quizOneQuestion holds question 9 alone.
type quizOneQuestion struct {
	QuizStore
	detail predictions.QuizDetail
}

func (s quizOneQuestion) QuizQuestionByID(_ context.Context, id int64) (predictions.QuizDetail, error) {
	if id != s.detail.Question.ID {
		return predictions.QuizDetail{}, predictions.ErrQuizNotFound
	}
	return s.detail, nil
}

func quizGet(t *testing.T, detail predictions.QuizDetail, src chartapi.Source, path string, identity *auth.Identity) *httptest.ResponseRecorder {
	t.Helper()
	opts := []Option{WithQuiz(quizOneQuestion{detail: detail})}
	if src != nil {
		opts = append(opts, WithQuizBars(src))
	}
	h, err := New(&fixture{}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "https://board.example"+path, nil)
	if identity != nil {
		r = r.WithContext(auth.WithIdentity(r.Context(), *identity))
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// quizBlockedBars answers no read until the read's context ends.
type quizBlockedBars struct{ calls atomic.Int32 }

func (f *quizBlockedBars) Bars(ctx context.Context, _ chartapi.Query) (chartapi.Response, error) {
	f.calls.Add(1)
	<-ctx.Done()
	return chartapi.Response{}, ctx.Err()
}

func TestQuizPageReadsNoBars(t *testing.T) {
	for name, detail := range map[string]predictions.QuizDetail{"before the reveal": quizAllKinds(), "after the reveal": revealed(quizAllKinds())} {
		t.Run(name, func(t *testing.T) {
			src := &quizBlockedBars{}
			w := quizGet(t, detail, src, "/quiz/9", &quizOperator)
			body := w.Body.String()
			if w.Code != http.StatusOK || src.calls.Load() != 0 {
				t.Fatalf("GET /quiz/9 = %d after %d reads", w.Code, src.calls.Load())
			}
			// The whole page is there, with the chart's frame.
			for _, want := range []string{"문제 본문입니다", `class="quiz-chart-head"`, `class="quiz-focus-item" data-item="7"`,
				`class="quiz-chart-canvas"`, "차트를 불러오는 중입니다.", `class="quiz-chart-notes"`, "Lightweight Charts™", "quiz-chart.js",
				`class="quiz-refill">빠진 봉 다시 받기</button>`} {
				if !strings.Contains(body, want) {
					t.Errorf("page lacks %q", want)
				}
			}
		})
	}
}

func TestQuizPageOmitsPermanentlyUnavailableChart(t *testing.T) {
	for _, test := range []struct {
		name   string
		symbol string
		reason string
	}{
		{"no source", "", "저장 봉 조회가 설정되지 않아 차트가 없습니다."},
		{"unserved symbol", "NASDAQ:AAPL", "이 종목은 저장 봉이 없어 차트를 그릴 수 없습니다."},
	} {
		t.Run(test.name, func(t *testing.T) {
			detail := quizAllKinds()
			recorded := &quizBlockedBars{}
			var src chartapi.Source
			if test.symbol != "" {
				detail.Question.Symbol = test.symbol
				src = recorded
			}
			w := quizGet(t, detail, src, "/quiz/9", &quizOperator)
			if w.Code != http.StatusOK || recorded.calls.Load() != 0 {
				t.Fatalf("GET /quiz/9 = %d after %d reads", w.Code, recorded.calls.Load())
			}
			body := w.Body.String()
			requireText(t, body, test.reason, `<form method="post" action="/quiz/9/answer" class="journal-form quiz-answer"`, "quiz-answer.js")
			rejectText(t, body, `class="quiz-chart panel"`, "quiz-chart-canvas", "quiz-chart-retry", "quiz-chart.js",
				"lightweight-charts.standalone.production.js")
		})
	}
}

func TestQuizChartStoredReadAsksNoFill(t *testing.T) {
	gap := quizCutoff.Add(-5 * time.Hour)
	for _, c := range []struct {
		name    string
		src     func() *quizBarSource // nil is an unconfigured chart API
		missing bool
		bars    int // missing_bars
	}{
		{"all stored", func() *quizBarSource { return &quizBarSource{} }, false, 0},
		{"one unknown slot", func() *quizBarSource { return &quizBarSource{gone: quizHours(gap)} }, true, 1},
		{"a no_trade slot only", func() *quizBarSource { return &quizBarSource{noTrade: quizHours(gap)} }, false, 0},
		{"a failed read", func() *quizBarSource { return &quizBarSource{err: chartapi.ErrUnavailable} }, true, 520},
		{"a series the API does not serve", func() *quizBarSource { return &quizBarSource{err: chartapi.ErrUnsupported} }, false, 0},
		{"an unconfigured source", nil, false, 0},
	} {
		for _, fill := range []string{"", "&fill=1"} {
			t.Run(c.name+fill, func(t *testing.T) {
				var recorded *quizBarSource
				var src chartapi.Source
				if c.src != nil {
					recorded = c.src()
					src = recorded
				}
				w := quizGet(t, quizAllKinds(), src, "/quiz/9/chart?revealed=0"+fill, &quizOperator)
				if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
					t.Fatalf("chart = %d %v %s", w.Code, w.Header(), w.Body.String())
				}
				var raw map[string]json.RawMessage
				var reply quizChartReply
				if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
					t.Fatal(err)
				}
				for _, key := range []string{"revealed", "chart", "notes", "missing", "wait", "gained"} {
					if _, ok := raw[key]; !ok {
						t.Errorf("answer lacks %q", key)
					}
				}
				if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
					t.Fatal(err)
				}
				if reply.Missing != c.missing || reply.MissingBars != c.bars {
					t.Errorf("missing = %v (%d bars), want %v (%d)", reply.Missing, reply.MissingBars, c.missing, c.bars)
				}
				if recorded == nil {
					return
				}
				if len(recorded.queries) == 0 {
					t.Fatal("no read")
				}
				for _, q := range recorded.queries {
					// A direct bar is never stored, so no read of it asks for stored bars only.
					if want := fill == "" && !q.Interval.Direct(); q.NoFill != want {
						t.Fatalf("query %+v, want NoFill = %v", q, want)
					}
				}
			})
		}
	}
}

// quizLaterBars answers every read with two days of bars past the asked end.
type quizLaterBars struct{ afterCutoffBars }

func (f *quizLaterBars) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	q.To = q.To.Add(48 * time.Hour)
	return f.afterCutoffBars.Bars(ctx, q)
}

func TestQuizChartAnswerStopsAtTheCutoffBeforeTheReveal(t *testing.T) {
	// A saved plan is in the view before the reveal, and would be drawn as mine.
	detail := quizAllKinds()
	detail.Answers = []predictions.QuizAnswerRow{{ID: 1, QuestionID: 9, ItemSeq: 3, AnsweredBy: predictions.AnsweredByOperator, CreatedAt: quizCutoff,
		Answer: json.RawMessage(`{"entry":"103","stop":"96","tp1":"123","tp2":"138","decision":"enter"}`)}}
	for _, fill := range []string{"", "&fill=1"} {
		w := quizGet(t, detail, &quizLaterBars{}, "/quiz/9/chart?revealed=0"+fill, &quizOperator)
		var reply struct {
			Chart map[string]json.RawMessage `json:"chart"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.Chart == nil {
			t.Fatalf("chart = %d %s", w.Code, w.Body.String())
		}
		for _, key := range []string{"spots", "plans", "mine", "cutoff_t"} {
			if _, ok := reply.Chart[key]; ok {
				t.Errorf("fill %q: unrevealed chart holds %s", fill, key)
			}
		}
		var bars []jBar
		if err := json.Unmarshal(reply.Chart["bars"], &bars); err != nil || len(bars) == 0 {
			t.Fatalf("bars = %s: %v", reply.Chart["bars"], err)
		}
		for _, bar := range bars {
			if !barTime(bar).Before(quizCutoff) {
				t.Fatalf("fill %q: unrevealed chart holds a bar at %s", fill, barTime(bar))
			}
		}
		if strings.Contains(w.Body.String(), "888888.5") {
			t.Errorf("fill %q: a price from after the cutoff is answered", fill)
		}
	}
}

func TestQuizChartRefusesAnotherStateAndStranger(t *testing.T) {
	blind, open := quizAllKinds(), revealed(quizAllKinds())
	for _, c := range []struct {
		name     string
		detail   predictions.QuizDetail
		path     string
		identity *auth.Identity
		want     int
	}{
		{"revealed in another tab", open, "/quiz/9/chart?revealed=0", &quizOperator, http.StatusConflict},
		{"revealed in another tab, filling", open, "/quiz/9/chart?revealed=0&fill=1", &quizOperator, http.StatusConflict},
		{"page says revealed, question is not", blind, "/quiz/9/chart?revealed=1&fill=1", &quizOperator, http.StatusConflict},
		{"no state named", blind, "/quiz/9/chart", &quizOperator, http.StatusConflict},
		{"no identity", blind, "/quiz/9/chart?revealed=0", nil, http.StatusForbidden},
		{"a service identity", blind, "/quiz/9/chart?revealed=0", &auth.Identity{Email: "operator@example.com", Service: "bot"}, http.StatusForbidden},
		{"unknown id", blind, "/quiz/10/chart?revealed=0", &quizOperator, http.StatusNotFound},
		{"bad id", blind, "/quiz/x/chart?revealed=0", &quizOperator, http.StatusNotFound},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := &quizBarSource{}
			w := quizGet(t, c.detail, src, c.path, c.identity)
			if w.Code != c.want {
				t.Fatalf("GET %s = %d, want %d: %s", c.path, w.Code, c.want, w.Body.String())
			}
			if body := w.Body.String(); strings.Contains(body, `"bars"`) || strings.Contains(body, `"chart"`) || len(src.queries) != 0 {
				t.Errorf("GET %s answered chart data or read bars: %s", c.path, body)
			}
		})
	}
}

// quizFillBars is quizBarSource whose every response carries one fill report.
type quizFillBars struct {
	quizBarSource
	report chartapi.FillReport
}

func (f *quizFillBars) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	out, err := f.quizBarSource.Bars(ctx, q)
	out.Fill, out.Inserted, out.Continuing = f.report.State, f.report.Inserted, f.report.Continuing
	return out, err
}

func TestQuizChartSaysWhetherToWaitAndWhatWasGained(t *testing.T) {
	type report = chartapi.FillReport
	for _, c := range []struct {
		name         string
		src          chartapi.Source
		wait, gained bool
	}{
		{"no fill state", &quizFillBars{}, false, false},
		{"none", &quizFillBars{report: report{State: chartapi.FillNone}}, false, false},
		{"skipped", &quizFillBars{report: report{State: chartapi.FillSkipped}}, false, false},
		{"ok", &quizFillBars{report: report{State: chartapi.FillOK}}, false, false},
		{"partial", &quizFillBars{report: report{State: chartapi.FillPartial}}, true, false},
		{"timeout", &quizFillBars{report: report{State: chartapi.FillTimeout}}, true, false},
		{"rate_limited", &quizFillBars{report: report{State: chartapi.FillRateLimited}}, true, false},
		{"busy", &quizFillBars{report: report{State: chartapi.FillBusy}}, true, false},
		{"error", &quizFillBars{report: report{State: chartapi.FillErrorState}}, true, false},
		{"unavailable", &quizFillBars{report: report{State: chartapi.FillUnavailable}}, true, false},
		{"continuing", &quizFillBars{report: report{State: chartapi.FillOK, Continuing: true}}, true, false},
		{"inserted", &quizFillBars{report: report{State: chartapi.FillOK, Inserted: 1}}, false, true},
		{"partial with inserted", &quizFillBars{report: report{State: chartapi.FillPartial, Inserted: 60}}, true, true},
		{"a failed read", &quizBarSource{err: chartapi.ErrUnavailable}, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, fill := range []string{"", "&fill=1"} {
				w := quizGet(t, quizAllKinds(), c.src, "/quiz/9/chart?revealed=0"+fill, &quizOperator)
				var reply quizChartReply
				if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
					t.Fatal(err)
				}
				// A stored read fills nothing, whatever the response says.
				wait, gained := c.wait && fill != "", c.gained && fill != ""
				if reply.Wait != wait || reply.Gained != gained {
					t.Errorf("fill %q: wait = %v, gained = %v, want %v and %v", fill, reply.Wait, reply.Gained, wait, gained)
				}
			}
		})
	}
}
