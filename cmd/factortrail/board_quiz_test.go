package main

import (
	"context"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type quizRevealFixture struct {
	board.QuizStore
	bounded bool
}

func (f *quizRevealFixture) RevealQuizQuestion(ctx context.Context, id int64) (predictions.QuizDetail, bool, error) {
	// quiz_reveal's path reads bars within a deadline; a direct call has none.
	_, f.bounded = ctx.Deadline()
	return predictions.QuizDetail{Question: predictions.QuizQuestionRow{ID: id}}, true, nil
}

type quizBarsFixture struct{ chartapi.Source }

// The board's reveal button takes quiz_reveal's path when the process has a
// stored-bar reader, and the store's own call without one.
func TestBoardQuizRevealTakesTheToolPath(t *testing.T) {
	for name, c := range map[string]struct {
		chart chartapi.Source
		bound bool
	}{"chart API": {quizBarsFixture{}, true}, "no stored bars": {nil, false}} {
		store := &quizRevealFixture{}
		opts := append([]board.Option{board.WithQuiz(store)}, quizRevealOptions(store, nil, c.chart, nil)...)
		h, err := board.New((*autotrader.Scoring)(nil), opts...)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "https://board.example/quiz/9/reveal", nil)
		r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: "operator@example.com"}))
		r.Header.Set("Origin", "https://board.example")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/quiz/9" || store.bounded != c.bound {
			t.Errorf("%s: reveal = %d %s, tool path = %v", name, w.Code, w.Header().Get("Location"), store.bounded)
		}
	}
}

// quizKlines serves Binance bars of one symbol without the network.
type quizKlines struct{ rows []binancepublic.Kline }

func (k quizKlines) ClosedUntil(_ context.Context, symbol, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	if symbol != "BTCUSDT" || tf != "1h" {
		return nil, errors.New("unexpected kline read " + symbol + " " + tf)
	}
	var out []binancepublic.Kline
	for _, b := range k.rows {
		if !b.Close.After(cutoff) {
			out = append(out, b)
		}
	}
	if count > 0 && len(out) > count {
		out = out[len(out)-count:]
	}
	return out, nil
}

// firstHitRevealStore answers a board reveal of a resolved BINANCE:BTCUSDT 1h
// question whose item declares first_hit {entry 100, stop 98, target 106}.
// Like the predictions store it reads the outcome window's bars through the
// lookup the reveal carries and grades the declared part from them.
type firstHitRevealStore struct {
	board.QuizStore
	lookup predictions.BarLookup
	bars   []predictions.QuizBar
	hit    string
}

func (s *firstHitRevealStore) RevealQuizQuestion(ctx context.Context, id int64) (predictions.QuizDetail, bool, error) {
	lookup := predictions.BarLookupFromContext(ctx)
	if lookup == nil {
		return predictions.QuizDetail{}, false, errors.New("first_hit bars are not configured")
	}
	s.lookup = lookup
	bars, err := lookup(ctx, "BINANCE:BTCUSDT", "1h", boardRevealOpen, boardRevealOpen.Add(2*time.Hour))
	if err != nil {
		return predictions.QuizDetail{}, false, err
	}
	s.bars = append(s.bars, bars...)
	s.hit = firstHitLong(s.bars)
	return predictions.QuizDetail{}, true, nil
}

// firstHitLong is the declared long's first touch: the entry fills on the
// first bar, then the first bar to reach the target or the stop decides it.
func firstHitLong(bars []predictions.QuizBar) string {
	entry, stop, target := big.NewRat(100, 1), big.NewRat(98, 1), big.NewRat(106, 1)
	filled := false
	for _, bar := range bars {
		low, ok1 := new(big.Rat).SetString(bar.Low)
		high, ok2 := new(big.Rat).SetString(bar.High)
		if !ok1 || !ok2 {
			return "ungraded"
		}
		if !filled {
			if low.Cmp(entry) > 0 || high.Cmp(entry) < 0 {
				continue
			}
			filled = true
		}
		if low.Cmp(stop) <= 0 {
			return "stop"
		}
		if high.Cmp(target) >= 0 {
			return "target"
		}
	}
	return "none"
}

var boardRevealOpen = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

// TestBoardQuizRevealReadsBinanceFirstHitBarsWithoutChartAPI: with no chart API
// and no retro upstream, the board's reveal button still decides a declared
// first_hit part of a BINANCE question from the Binance klines reader.
func TestBoardQuizRevealReadsBinanceFirstHitBarsWithoutChartAPI(t *testing.T) {
	klines := quizKlines{rows: []binancepublic.Kline{
		{Open: boardRevealOpen, Close: boardRevealOpen.Add(time.Hour), O: "100", H: "103", L: "99", C: "102"},
		{Open: boardRevealOpen.Add(time.Hour), Close: boardRevealOpen.Add(2 * time.Hour), O: "102", H: "106.5", L: "101", C: "106"},
	}}
	store := &firstHitRevealStore{}
	opts := append([]board.Option{board.WithQuiz(store)}, quizRevealOptions(store, nil, nil, klines)...)
	h, err := board.New((*autotrader.Scoring)(nil), opts...)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "https://board.example/quiz/9/reveal", nil)
	r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: "operator@example.com"}))
	r.Header.Set("Origin", "https://board.example")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/quiz/9" {
		t.Fatalf("reveal = %d %s", w.Code, w.Body.String())
	}
	if store.lookup == nil || len(store.bars) != 2 ||
		store.bars[0].Low != "99" || store.bars[0].High != "103" ||
		store.bars[1].Low != "101" || store.bars[1].High != "106.5" || store.hit != "target" {
		t.Fatalf("lookup = %v, bars = %+v, hit = %q", store.lookup != nil, store.bars, store.hit)
	}
}

// upbitRevealStore stands in for the predictions store's reveal of an existing
// resolved UPBIT:BTCKRW 1h quiz with a declared first_hit: like the store it
// reads the outcome window's bars through the lookup before its reveal
// transaction, and writes nothing when the read fails.
type upbitRevealStore struct {
	board.QuizStore
	committed bool
	barErr    error
}

func (s *upbitRevealStore) RevealQuizQuestion(ctx context.Context, id int64) (predictions.QuizDetail, bool, error) {
	lookup := predictions.BarLookupFromContext(ctx)
	if lookup == nil {
		return predictions.QuizDetail{}, false, errors.New("first_hit bars are not configured")
	}
	if _, s.barErr = lookup(ctx, "UPBIT:BTCKRW", "1h", boardRevealOpen, boardRevealOpen.Add(time.Hour)); s.barErr != nil {
		return predictions.QuizDetail{}, false, s.barErr
	}
	s.committed = true
	return predictions.QuizDetail{}, true, nil
}

// TestBoardQuizRevealRefusesUnconfiguredUpbitReaderBeforeWriting: a board with
// only the Binance reader binds the reveal path, but an existing UPBIT quiz
// whose first_hit needs bars must not commit a reveal with an ungraded result.
// The lookup reports the missing reader and the store writes nothing.
func TestBoardQuizRevealRefusesUnconfiguredUpbitReaderBeforeWriting(t *testing.T) {
	klines := quizKlines{rows: []binancepublic.Kline{
		{Open: boardRevealOpen, Close: boardRevealOpen.Add(time.Hour), O: "100", H: "103", L: "99", C: "102"},
	}}
	store := &upbitRevealStore{}
	opts := append([]board.Option{board.WithQuiz(store)}, quizRevealOptions(store, nil, nil, klines)...)
	h, err := board.New((*autotrader.Scoring)(nil), opts...)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "https://board.example/quiz/9/reveal", nil)
	r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: "operator@example.com"}))
	r.Header.Set("Origin", "https://board.example")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || store.barErr == nil || !strings.Contains(store.barErr.Error(), "UPBIT") || store.committed {
		t.Fatalf("reveal = %d, barErr = %v, committed = %v", w.Code, store.barErr, store.committed)
	}
	if body := w.Body.String(); !strings.Contains(body, "UPBIT") || !strings.Contains(body, "retro") || !strings.Contains(body, "설정") {
		t.Errorf("503 does not explain which reader to configure: %s", body)
	}
}

type revealedQuizPageStore struct {
	board.QuizStore
	detail predictions.QuizDetail
}

func (s revealedQuizPageStore) QuizQuestionByID(context.Context, int64) (predictions.QuizDetail, error) {
	return s.detail, nil
}

type outcomePageKlines struct {
	quizKlines
	calls int
	err   error
}

func (k *outcomePageKlines) ClosedUntil(ctx context.Context, symbol, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	k.calls++
	if k.err != nil {
		return nil, k.err
	}
	return k.quizKlines.ClosedUntil(ctx, symbol, tf, cutoff, count)
}

func TestBoardQuizFirstHitUsesStoredGrade(t *testing.T) {
	const gap = "저장된 봉이 없는 구간이 있어 먼저 닿은 쪽을 판정하지 못함"
	const graded = "먼저 닿은 쪽은 공개 때 채점에 반영했습니다."
	const absent = "공개 때 저장한 판정이 없습니다."
	for _, tc := range []struct {
		name, mode, result, want string
		readerErr                error
	}{
		{"backfilled after an ungraded reveal", predictions.QuizResolved, predictions.ResultUngraded, gap, nil},
		{"reader outage after a graded reveal", predictions.QuizResolved, predictions.ResultCorrect, graded, errors.New("reader down")},
		{"no saved grade", predictions.QuizResolved, "", absent, nil},
		{"live", predictions.QuizLive, "", "실시간 문제는 먼저 닿은 쪽을 자동으로 판정하지 않습니다.", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := boardRevealOpen
			reveal := start.Add(2 * time.Hour)
			store := revealedQuizPageStore{detail: predictions.QuizDetail{
				Question: predictions.QuizQuestionRow{ID: 9, Symbol: "BINANCE:BTCUSDT", TF: "1h",
					CutoffAt: start, OutcomeUntil: reveal, Mode: tc.mode, Prompt: "first hit"},
				RevealedAt: &reveal,
				Items: []predictions.QuizItemRow{{Seq: 1, Kind: predictions.QuizOutcomeGuess,
					AnswerKey: []byte(`{"direction":"up"}`), FirstHit: []byte(`{"entry":"100","stop":"98","target":"106"}`)}},
			}}
			if tc.result != "" {
				store.detail.Answers = []predictions.QuizAnswerRow{{ID: 1, ItemSeq: 1, Answer: []byte(`{"direction":"up","first_hit":"target"}`)}}
				grade := predictions.QuizGradeRow{AnswerID: 1, ItemSeq: 1, Grader: predictions.GraderAuto, Result: tc.result}
				if tc.result == predictions.ResultUngraded {
					reason := gap
					grade.Reason = &reason
				}
				store.detail.Grades = []predictions.QuizGradeRow{grade}
			}
			reader := &outcomePageKlines{quizKlines: quizKlines{rows: []binancepublic.Kline{
				{Open: start, Close: start.Add(time.Hour), O: "100", H: "103", L: "99", C: "102"},
				{Open: start.Add(time.Hour), Close: reveal, O: "102", H: "107", L: "101", C: "106"},
			}}, err: tc.readerErr}
			opts := append([]board.Option{board.WithQuiz(store)}, quizRevealOptions(store, nil, nil, reader)...)
			h, err := board.New((*autotrader.Scoring)(nil), opts...)
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodGet, "https://board.example/quiz/9", nil)
			r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: "operator@example.com"}))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			want := "<dt>먼저 닿는 곳</dt><dd>" + tc.want + "</dd>"
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) || reader.calls != 0 {
				t.Errorf("GET status %d, reader calls %d, want outcome row %s", w.Code, reader.calls, want)
			}
		})
	}
}

// TestBoardQuizShowsStoredFirstHitDecision: after the reveal the page shows
// the stored first_hit decision per item, with the four texts, and reads no
// bars for it.
func TestBoardQuizShowsStoredFirstHitDecision(t *testing.T) {
	const (
		targetText = "목표가에 먼저 닿았습니다."
		stopText   = "손절가에 먼저 닿았습니다."
		noneText   = "진입한 뒤 손절가나 목표가에 닿지 않았거나, 진입가에 닿지 않았습니다."
		reasonText = "저장된 봉이 없는 구간이 있어 먼저 닿은 쪽을 판정하지 못함"
		absentText = "공개 때 저장한 판정이 없습니다."
		liveText   = "실시간 문제는 먼저 닿은 쪽을 자동으로 판정하지 않습니다."
	)
	for _, tc := range []struct {
		name     string
		mode     string
		decision *predictions.QuizFirstHitDecision
		want     string
	}{
		{"target", predictions.QuizResolved, &predictions.QuizFirstHitDecision{Hit: "target"}, targetText},
		{"stop", predictions.QuizResolved, &predictions.QuizFirstHitDecision{Hit: "stop"}, stopText},
		{"none", predictions.QuizResolved, &predictions.QuizFirstHitDecision{Hit: "none"}, noneText},
		{"reason", predictions.QuizResolved, &predictions.QuizFirstHitDecision{Reason: reasonText}, reasonText},
		{"NULL", predictions.QuizResolved, nil, absentText},
		{"live", predictions.QuizLive, nil, liveText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := boardRevealOpen
			reveal := start.Add(2 * time.Hour)
			store := revealedQuizPageStore{detail: predictions.QuizDetail{
				Question: predictions.QuizQuestionRow{ID: 9, Symbol: "BINANCE:BTCUSDT", TF: "1h",
					CutoffAt: start, OutcomeUntil: reveal, Mode: tc.mode, Prompt: "first hit"},
				RevealedAt: &reveal,
				Items: []predictions.QuizItemRow{{Seq: 1, Kind: predictions.QuizOutcomeGuess,
					AnswerKey: []byte(`{"direction":"up"}`), FirstHit: []byte(`{"entry":"100","stop":"98","target":"106"}`),
					FirstHitDecision: tc.decision}},
			}}
			reader := &outcomePageKlines{quizKlines: quizKlines{rows: []binancepublic.Kline{
				{Open: start, Close: start.Add(time.Hour), O: "100", H: "103", L: "99", C: "102"},
			}}, err: errors.New("the bar reader must not run")}
			opts := append([]board.Option{board.WithQuiz(store)}, quizRevealOptions(store, nil, nil, reader)...)
			h, err := board.New((*autotrader.Scoring)(nil), opts...)
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodGet, "https://board.example/quiz/9", nil)
			r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: "operator@example.com"}))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			want := "<dt>먼저 닿는 곳</dt><dd>" + tc.want + "</dd>"
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) || reader.calls != 0 {
				t.Errorf("GET status %d, reader calls %d, want outcome row %s", w.Code, reader.calls, want)
			}
		})
	}
}
