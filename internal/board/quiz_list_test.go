package board

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func TestBuildQuizList(t *testing.T) {
	early := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	later := early.Add(time.Hour)
	questions := []predictions.QuizSummary{
		{ID: 76, ItemCount: 2, AnsweredItems: 2, Symbol: "BTC", TF: "1h"},
		{ID: 35, ItemCount: 3, AnsweredItems: 1, LastAnsweredAt: &later, Symbol: "BTC", TF: "1h"},
		{ID: 40, ItemCount: 3, AnsweredItems: 1, LastAnsweredAt: &early, Symbol: "BTC", TF: "4h"},
		{ID: 36, ItemCount: 2, AnsweredItems: 1, LastAnsweredAt: &later, Symbol: "ETH", TF: "1h"},
		{ID: 75, ItemCount: 1, AnsweredItems: 1, Symbol: "ETH", TF: "1h"},
		{ID: 99, ItemCount: 3, RevealedAt: &early, Symbol: "BTC", TF: "1h"},
		{ID: 98, ItemCount: 3, RevealedAt: &early, Symbol: "BTC", TF: "4h"},
		{ID: 91, ItemCount: 1, AnsweredItems: 1, RevealedAt: &early, Symbol: "BTC", TF: "1h", Archive: &predictions.QuizArchiveState{Reason: "outdated"}},
		{ID: 90, Symbol: "ETH", TF: "4h", Archive: &predictions.QuizArchiveState{Reason: "repeat"}},
	}
	for id := int64(1); id <= 22; id++ {
		questions = append(questions, predictions.QuizSummary{ID: id, Symbol: "BTC", TF: "1h"})
	}
	unanswered := func(first, last, step int64) []int64 {
		var ids []int64
		for id := first; id != last+step; id += step {
			ids = append(ids, id)
		}
		return ids
	}
	type result struct {
		main, group                                          []int64
		count, recommendation, action, moreURL, empty, clear string
		moreCount                                            int
	}
	tests := []struct {
		name, query string
		noQuestions bool
		want        result
	}{
		{"todo, ties and limit", "", false, result{main: append([]int64{36, 35, 40}, unanswered(22, 6, -1)...), group: []int64{76, 75}, count: "모두 27개", recommendation: "답하다 만 문제 · 1문항 남음", action: "이어서 풀기", moreCount: 5, moreURL: "/quiz?show=40#quiz-5"}},
		{"show alone keeps recommendation", "show=40", false, result{main: append([]int64{36, 35, 40}, unanswered(22, 1, -1)...), group: []int64{76, 75}, count: "모두 27개", recommendation: "답하다 만 문제 · 1문항 남음", action: "이어서 풀기"}},
		{"explicit todo clears recommendation", "sort=todo", false, result{main: append([]int64{36, 35, 40}, unanswered(22, 6, -1)...), group: []int64{76, 75}, count: "모두 27개", action: "이어서 풀기", moreCount: 5, moreURL: "/quiz?show=40&sort=todo#quiz-5"}},
		{"new", "sort=new", false, result{main: append([]int64{40, 36, 35}, unanswered(22, 6, -1)...), group: []int64{76, 75}, count: "모두 27개", action: "이어서 풀기", moreCount: 5, moreURL: "/quiz?show=40&sort=new#quiz-5"}},
		{"old", "sort=old", false, result{main: unanswered(1, 20, 1), group: []int64{75, 76}, count: "모두 27개", action: "풀기", moreCount: 5, moreURL: "/quiz?show=40&sort=old#quiz-21"}},
		{"status open", "status=open", false, result{main: unanswered(22, 3, -1), count: "거른 결과 22개", action: "풀기", moreCount: 2, moreURL: "/quiz?show=40&status=open#quiz-2"}},
		{"status answered", "status=answered", false, result{main: []int64{36, 35, 40}, group: []int64{76, 75}, count: "거른 결과 5개", action: "이어서 풀기"}},
		{"filters compose", "symbol=BTC&tf=1h&status=answered", false, result{main: []int64{35}, group: []int64{76}, count: "거른 결과 2개", action: "이어서 풀기"}},
		{"filtered more link", "symbol=BTC&tf=1h&status=open&show=20&sort=old", false, result{main: unanswered(1, 20, 1), count: "거른 결과 22개", action: "풀기", moreCount: 2, moreURL: "/quiz?show=40&sort=old&status=open&symbol=BTC&tf=1h#quiz-21"}},
		{"revealed default is new", "tab=revealed", false, result{main: []int64{99, 98}, count: "모두 2개", action: "결과 보기"}},
		{"archive reason precedes reveal", "tab=archived&status=outdated", false, result{main: []int64{91}, count: "거른 결과 1개", action: "열기"}},
		{"unknown timeframe", "tab=archived&tf=unknown", false, result{count: "거른 결과 0개", empty: "조건에 맞는 문제가 없습니다", clear: "/quiz?tab=archived"}},
		{"other tab matches symbol and timeframe", "tab=archived&symbol=BTC&tf=4h&status=outdated&sort=old&show=40", false, result{count: "거른 결과 0개", empty: "조건에 맞는 문제가 없습니다", clear: "/quiz?tab=archived"}},
		{"no questions", "tab=archived", true, result{empty: "아직 문제가 없습니다"}},
	}
	rowIDs := func(rows []quizListRow) []int64 {
		var ids []int64
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		return ids
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query, err := url.ParseQuery(tt.query)
			if err != nil {
				t.Fatal(err)
			}
			p, ok := parseQuizListParams(query)
			if !ok {
				t.Fatalf("invalid fixture query %q", tt.query)
			}
			source := questions
			if tt.noQuestions {
				source = nil
			}
			page := buildQuizList(source, p)
			got := result{main: rowIDs(page.Rows), group: rowIDs(page.Answered), count: page.CountText,
				moreURL: page.MoreURL, moreCount: page.MoreCount, empty: page.Empty, clear: page.ClearURL}
			if len(page.Rows) > 0 {
				got.recommendation, got.action = page.Rows[0].Recommendation, page.Rows[0].Action
				for _, row := range page.Rows[1:] {
					if row.Recommendation != "" {
						t.Errorf("unexpected recommendation on %d", row.ID)
					}
				}
			}
			want := tt.want
			if !slices.Equal(got.main, want.main) || !slices.Equal(got.group, want.group) ||
				got.count != want.count || got.recommendation != want.recommendation || got.action != want.action ||
				got.moreCount != want.moreCount || got.moreURL != want.moreURL || got.empty != want.empty || got.clear != want.clear {
				t.Fatalf("page = %+v, want %+v", got, want)
			}
			for _, row := range page.Answered {
				if row.Action != "답 확인하기" {
					t.Errorf("answered action for %d = %q", row.ID, row.Action)
				}
			}
			if tt.noQuestions {
				if len(page.Tabs) != 0 || len(page.Filters) != 0 {
					t.Errorf("empty board has tabs or filters: %+v", page)
				}
				return
			}
			if counts := []int{page.Tabs[0].Count, page.Tabs[1].Count, page.Tabs[2].Count}; !slices.Equal(counts, []int{27, 2, 2}) {
				t.Errorf("tab totals = %v", counts)
			}
			if p.symbol == "BTC" && p.tf == "4h" {
				if len(page.OtherTabs) != 2 {
					t.Fatalf("other tabs = %+v", page.OtherTabs)
				}
				for i, path := range []string{"/quiz?symbol=BTC&tf=4h", "/quiz?symbol=BTC&tab=revealed&tf=4h"} {
					if tab := page.OtherTabs[i]; tab.URL != path || tab.FilteredCount != 1 {
						t.Errorf("other tab %d = %+v", i, tab)
					}
				}
			}
		})
	}
}

func TestBuildQuizListEmptyTabs(t *testing.T) {
	for _, tc := range []struct {
		query, text, other string
	}{
		{"", "지금 풀 문제가 없습니다", "revealed"},
		{"tab=revealed", "아직 푼 문제가 없습니다", "open"},
		{"tab=archived", "보관한 문제가 없습니다", "open"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			query, _ := url.ParseQuery(tc.query)
			p, _ := parseQuizListParams(query)
			q := predictions.QuizSummary{ID: 1}
			if tc.other == "revealed" {
				at := time.Now()
				q.RevealedAt = &at
			}
			page := buildQuizList([]predictions.QuizSummary{q}, p)
			if page.Empty != tc.text || page.ClearURL != "" || len(page.OtherTabs) != 1 || page.OtherTabs[0].Key != tc.other {
				t.Fatalf("empty tab = %+v", page)
			}
		})
	}
	p, _ := parseQuizListParams(nil)
	page := buildQuizList([]predictions.QuizSummary{{ID: 1, ItemCount: 1}, {ID: 2, ItemCount: 2}}, p)
	if got := page.Rows[0]; got.ID != 2 || got.Recommendation != "아직 답하지 않은 가장 새 문제" {
		t.Errorf("recommendation = %+v", got)
	}
}

type quizListFixture struct {
	archiveBoardFixture
	mu     sync.Mutex
	reads  []int64
	failID int64
}

func (f *quizListFixture) QuizQuestionByID(_ context.Context, id int64) (predictions.QuizDetail, error) {
	f.mu.Lock()
	f.reads = append(f.reads, id)
	f.mu.Unlock()
	if id == f.failID {
		return predictions.QuizDetail{}, errors.New("fixture read failure")
	}
	return f.detail, nil
}

func newQuizListSheet(t *testing.T, store QuizStore) *sheet {
	t.Helper()
	h, err := New(&fixture{}, WithQuiz(store))
	if err != nil {
		t.Fatal(err)
	}
	return &sheet{t: t, h: h}
}

func TestQuizListAddresses(t *testing.T) {
	f := &quizListFixture{}
	f.rows = []predictions.QuizSummary{{ID: 1, Symbol: "BTC", TF: "1h"}}
	s := newQuizListSheet(t, f)
	for _, query := range []string{
		"tab=unknown", "tab=open", "tab=", "status=unknown", "status=repeat", "tab=revealed&status=answered",
		"tab=revealed&status=", "tab=archived&status=answered", "sort=unknown", "sort=", "tab=revealed&sort=todo",
		"tab=archived&sort=todo", "show=unknown", "show=", "show=0", "show=-20", "show=21", "show=9999999999999999999999",
	} {
		t.Run(query, func(t *testing.T) {
			if w := s.do(http.MethodGet, "/quiz?"+query, "", "", &quizOperator); w.Code != http.StatusBadRequest {
				t.Errorf("%s status = %d", query, w.Code)
			}
		})
	}
	requireText(t, s.page("/quiz?symbol=unknown"), "조건에 맞는 문제가 없습니다", `href="/quiz">조건 모두 지우기`)
	requireText(t, s.page("/quiz?symbol=&tf=&status=&sort=todo"), "모두 1개")
	for _, tc := range []struct {
		path, location string
		code           int
	}{
		{"/quiz/open?no=24", "/quiz/24", http.StatusSeeOther},
		{"/quiz/open?no=abc", "", http.StatusBadRequest},
		{"/quiz/open?no=0", "", http.StatusBadRequest},
		{"/quiz/open?no=", "", http.StatusBadRequest},
		{"/quiz/open", "", http.StatusBadRequest},
	} {
		w := s.do(http.MethodGet, tc.path, "", "", &quizOperator)
		if w.Code != tc.code || w.Header().Get("Location") != tc.location || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s = %d, %v", tc.path, w.Code, w.Header())
		}
	}
	for _, path := range []string{"/quiz", "/quiz/open?no=24"} {
		w := s.do(http.MethodGet, path, "", "", nil)
		if w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("unauthenticated %s = %d, %v", path, w.Code, w.Header())
		}
	}
}

func TestQuizListMoreRendersOnePrefix(t *testing.T) {
	f := &quizListFixture{}
	for id := int64(1); id <= 45; id++ {
		f.rows = append(f.rows, predictions.QuizSummary{ID: id, ItemCount: 2})
	}
	at := time.Now()
	f.rows = append(f.rows, predictions.QuizSummary{ID: 100, ItemCount: 1, AnsweredItems: 1, LastAnsweredAt: &at})
	s := newQuizListSheet(t, f)
	mainRows := regexp.MustCompile(`<li id="quiz-([0-9]+)">`)
	check := func(path string, first, n, more int) string {
		t.Helper()
		body := s.page(path)
		main, group, ok := strings.Cut(body, `<section aria-labelledby="quiz-list-answered">`)
		if !ok {
			t.Fatalf("%s lacks answered group", path)
		}
		requireText(t, group, "다 답함 · 공개 전 (1)", `id="quiz-100"`, "답 확인하기")
		requireText(t, main, fmt.Sprintf("%d개 더 보기", more))
		rows := mainRows.FindAllStringSubmatch(main, -1)
		if len(rows) != n {
			t.Fatalf("%s main rows = %d, want %d", path, len(rows), n)
		}
		for i, row := range rows {
			if want := strconv.Itoa(first - i); row[1] != want {
				t.Fatalf("%s row %d = %s, want %s", path, i, row[1], want)
			}
		}
		return main
	}
	requireText(t, check("/quiz?show=20", 45, 20, 20), `href="/quiz?show=40#quiz-25"`, "45개 가운데 20개를 보고 있습니다.")
	requireText(t, check("/quiz?show=40", 45, 40, 5), `href="/quiz?show=60#quiz-5"`, "45개 가운데 40개를 보고 있습니다.")
	f.rows = append(f.rows, predictions.QuizSummary{ID: 46, ItemCount: 2})
	requireText(t, check("/quiz?show=40", 46, 40, 6), "46개 가운데 40개를 보고 있습니다.", `id="quiz-25"`)
	last := s.page("/quiz?show=60")
	requireText(t, last, "46개 가운데 46개를 보고 있습니다.")
	rejectText(t, last, "개 더 보기")
}

func TestQuizListReadsOnlyRenderedRevealedRowsAndKeepsOtherTabsBlind(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	f := &quizListFixture{failID: 45}
	f.detail = predictions.QuizDetail{
		RevealedAt: &at,
		Items:      []predictions.QuizItemRow{{Seq: 1, Kind: predictions.QuizFree}, {Seq: 2, Kind: predictions.QuizFree}},
		Answers:    []predictions.QuizAnswerRow{{ID: 1, ItemSeq: 1, Answer: []byte(`{"text":"answer"}`)}},
		Grades:     []predictions.QuizGradeRow{{AnswerID: 1, ItemSeq: 1, Result: predictions.ResultCorrect}},
	}
	for id := int64(1); id <= 45; id++ {
		f.rows = append(f.rows, predictions.QuizSummary{ID: id, RevealedAt: &at})
	}
	open := predictions.QuizSummary{ID: 46, Symbol: "UPBIT:BTCKRW", TF: "1h", CutoffAt: at, Author: "private-list-author",
		ItemCount: 2, Prompt: "어떻게 움직였을까요?", FirstHitLevels: []predictions.QuizFirstHitLevels{{Entry: "100", Stop: "90", Target: "110"}}}
	archive := predictions.QuizSummary{ID: 47, Author: "revealed-list-author", RevealedAt: &at, Archive: &predictions.QuizArchiveState{Reason: "repeat"}}
	unrevealedArchive := predictions.QuizSummary{ID: 48, Author: "private-list-author", Archive: &predictions.QuizArchiveState{Reason: "repeat"}}
	f.rows = append(f.rows, open, archive, unrevealedArchive)
	s := newQuizListSheet(t, f)
	requireText(t, quizListText(s.page("/quiz?tab=revealed&show=20")), quizScoreUnavailable, "공개됨 · 맞음 1/2 · 답 없음 1")
	slices.Sort(f.reads)
	if len(f.reads) != 20 || f.reads[0] != 26 || f.reads[19] != 45 {
		t.Fatalf("detail reads = %v", f.reads)
	}
	for i, id := range f.reads {
		if id != int64(26+i) {
			t.Fatalf("unexpected detail reads = %v", f.reads)
		}
	}
	f.reads = nil
	f.detail.RevealedAt = nil
	f.detail.Items[0].AnswerKey = []byte(`{"text":"private-list-answer"}`)
	f.detail.Items[0].Explanation = "private-list-explanation"
	f.detail.Items[0].Concept = "private-list-concept"
	body := s.page("/quiz")
	requireText(t, body, "46번", "UPBIT:BTCKRW", "1시간봉", "2문항", "2026-12-01 09:00 KST",
		"답하지 않음", open.Prompt, "지금 풀 문제", "번호로 열기", `action="/quiz/open"`)
	requireText(t, quizListText(body), "진입 100 · 손절 90 · 목표 110")
	rejectText(t, body, "private-list-author", "private-list-answer", "private-list-explanation", "private-list-concept", "/reveal")
	archived := s.page("/quiz?tab=archived")
	requireText(t, archived, "revealed-list-author", "<strong>공개됨</strong>")
	rejectText(t, archived, quizScoreUnavailable, "private-list-author", "private-list-answer", "private-list-explanation", "private-list-concept", "/reveal")
	if len(f.reads) != 0 {
		t.Fatalf("open and archived tabs read details: %v", f.reads)
	}
}

func TestQuizDeadlineOrder(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 50, 0, 0, kst)
	old := nowFunc
	defer func() { nowFunc = old }()
	nowFunc = func() time.Time { return now }
	early := now.Add(130 * time.Minute)
	later := now.Add(24 * time.Hour)
	expired := now.Add(-time.Second)
	rows := []predictions.QuizSummary{
		{ID: 6, ItemCount: 2, AnsweredItems: 1, AnswerUntil: &expired},
		{ID: 5, ItemCount: 1},
		{ID: 4, ItemCount: 1, AnsweredItems: 1, AnswerUntil: new(now.Add(time.Minute))},
		{ID: 3, ItemCount: 1, BoardRound: "r", Prompt: "3/3", AnswerUntil: &early},
		{ID: 2, ItemCount: 1, BoardRound: "r", Prompt: "2/3", AnswerUntil: &later},
		{ID: 1, ItemCount: 1, BoardRound: "r", Prompt: "1/3"},
	}
	params, _ := parseQuizListParams(nil)
	page := buildQuizList(rows, params)
	var ids []int64
	for _, row := range page.Rows {
		ids = append(ids, row.ID)
	}
	if !slices.Equal(ids, []int64{3, 2, 6, 5, 1}) || len(page.Answered) != 1 || page.Answered[0].ID != 4 || !page.Rows[0].Main || page.Rows[0].Recommendation == "" {
		t.Fatalf("order: %v %+v", ids, page)
	}
	if nav := quizSetNavOf(rows, 2); nav.Previous != 1 || nav.Next != 3 {
		t.Fatal(nav)
	}
	for i, want := range []string{"오늘 13:00까지 · 2시간 10분 남음", "내일 10:50까지 · 24시간 남음", "기한 지남", "", ""} {
		if page.Rows[i].Deadline != want {
			t.Errorf("%d: %q", i, page.Rows[i].Deadline)
		}
	}
	if got := quizDeadlineText(now.Add(48*time.Hour), now); got != "1/2 10:50까지 · 48시간 남음" {
		t.Fatal(got)
	}
	f := &quizListFixture{}
	f.rows = rows
	s := newQuizListSheet(t, f)
	requireText(t, s.page("/quiz"), "오늘 13:00까지 · 2시간 10분 남음", "내일 10:50까지", "기한 지남", "지금 풀 문제")
}

func TestQuizStockListAndDetailBeforeReveal(t *testing.T) {
	f := &quizListFixture{}
	f.detail = quizAllKinds()
	q := &f.detail.Question
	q.Symbol, q.TF = "NASDAQ:AAPL", "1d"
	source := "secret-source"
	q.SourceRef = &source
	f.detail.Items = f.detail.Items[:1]
	f.rows = []predictions.QuizSummary{{ID: q.ID, Symbol: q.Symbol, TF: q.TF, Prompt: q.Prompt, ItemCount: len(f.detail.Items)}}
	src := &quizBlockedBars{}
	h, err := New(&fixture{}, WithQuiz(f), WithQuizBars(src))
	if err != nil {
		t.Fatal(err)
	}
	s := &sheet{t: t, h: h}
	for _, path := range []string{"/quiz", "/quiz/9"} {
		w := s.do(http.MethodGet, path, "", "", &quizOperator)
		if w.Code != http.StatusOK || src.calls.Load() != 0 {
			t.Fatalf("%s = %d after %d reads", path, w.Code, src.calls.Load())
		}
		body := w.Body.String()
		requireText(t, body, q.Symbol)
		if path == "/quiz/9" {
			requireText(t, body, "이 종목은 저장 봉이 없어 차트를 그릴 수 없습니다.")
			rejectText(t, body, "quiz-chart-canvas")
		}
		_, main, found := strings.Cut(body, "<main>")
		if !found {
			t.Fatalf("%s has no main content", path)
		}
		rejectText(t, main, "secret", "order_block", "111.111", "매수 박스", "answer_key", "anchors", "source_ref")
	}
}
