package quizprefill

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// Questions is the same list and detail reader the quiz page uses.
type Questions interface {
	ListQuizQuestions(context.Context, predictions.QuizFilter) ([]predictions.QuizSummary, error)
	QuizQuestionByID(context.Context, int64) (predictions.QuizDetail, error)
}

type seriesKey struct {
	symbol   string
	series   chartapi.Series
	interval chartapi.Interval
}

type span struct{ from, until time.Time }

type seriesPlan struct {
	key     seriesKey
	windows []span
}

func (p seriesPlan) token(i int) Token {
	return Token{Symbol: p.key.symbol, Interval: p.key.interval, From: p.windows[i].from}
}

// Token names one window of the plan by symbol, interval and window start. The
// zero Token names none.
type Token struct {
	Symbol   string
	Interval chartapi.Interval
	From     time.Time
}

const tokenTime = "2006-01-02T15:04:05Z"

// String writes the token, as in UPBIT:BTCKRW/1m/2026-05-20T00:00:00Z. The
// zero Token is the empty string.
func (t Token) String() string {
	if t.Symbol == "" {
		return ""
	}
	return t.Symbol + "/" + string(t.Interval) + "/" + t.From.UTC().Format(tokenTime)
}

// ParseToken reads a token as String writes it.
func ParseToken(text string) (Token, error) {
	symbol, rest, _ := strings.Cut(text, "/")
	interval, at, _ := strings.Cut(rest, "/")
	from, timeErr := time.Parse(tokenTime, at)
	_, symbolErr := predictionscore.ParseSymbol(symbol)
	t := Token{Symbol: symbol, Interval: chartapi.Interval(interval), From: from}
	if timeErr != nil || symbolErr != nil ||
		t.Interval != chartapi.Interval1m && t.Interval != chartapi.Interval1d || t.String() != text {
		return Token{}, errors.New("invalid resume token")
	}
	return t, nil
}

// compareTokens is the fixed order of a run: symbol, interval, then the newest
// window first. Every window comes after the zero Token.
func compareTokens(a, b Token) int {
	return cmp.Or(strings.Compare(a.Symbol, b.Symbol),
		strings.Compare(string(a.Interval), string(b.Interval)), b.From.Compare(a.From))
}

// tokenAfter names the window that follows window j of series i, "" after the
// last one.
func tokenAfter(plan []seriesPlan, i, j int) string {
	for ; i < len(plan); i, j = i+1, -1 {
		if j+1 < len(plan[i].windows) {
			return plan[i].token(j + 1).String()
		}
	}
	return ""
}

func (r Runner) plan(ctx context.Context, report *Report) ([]seriesPlan, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := r.Questions.ListQuizQuestions(ctx, predictions.QuizFilter{Limit: predictions.MaxListLimit})
	if err != nil {
		return nil, err
	}
	report.Questions = len(rows)
	report.Truncated = len(rows) == predictions.MaxListLimit
	ranges := make(map[seriesKey][]span)
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		detail, err := r.Questions.QuizQuestionByID(ctx, row.ID)
		if err != nil {
			return nil, err
		}
		if detail.Archive != nil {
			report.SkippedQuestions++
			continue
		}
		bounds, ok := board.QuizChartRangeFor(detail.View(), r.Now())
		if !ok {
			report.SkippedQuestions++
			continue
		}
		if _, direct := chartapi.Direct(bounds.Series, bounds.SourceStep); direct {
			// The page reads these bars from the exchange and nothing stores them.
			report.NoFillQuestions++
			continue
		}
		interval := chartapi.Interval1m
		if bounds.SourceStep == 24*time.Hour {
			interval = chartapi.Interval1d
		}
		// The initial history and outcome, if any, meet at the cutoff.
		key := seriesKey{symbol: detail.Question.Symbol, series: bounds.Series, interval: interval}
		ranges[key] = append(ranges[key], span{bounds.From, bounds.Until})
	}

	plan := make([]seriesPlan, 0, len(ranges))
	for key, spans := range ranges {
		width := 24 * time.Hour
		if key.interval == chartapi.Interval1d {
			width = chartapi.MaxSpan(key.series, 24*time.Hour)
		}
		plan = append(plan, seriesPlan{key: key, windows: splitWindows(spans, width)})
	}
	slices.SortFunc(plan, func(a, b seriesPlan) int {
		return compareTokens(Token{Symbol: a.key.symbol, Interval: a.key.interval},
			Token{Symbol: b.key.symbol, Interval: b.key.interval})
	})
	return plan, nil
}

func splitWindows(spans []span, width time.Duration) []span {
	sort.Slice(spans, func(i, j int) bool { return spans[i].from.Before(spans[j].from) })
	merged := spans[:0]
	for _, s := range spans {
		if n := len(merged); n > 0 && !s.from.After(merged[n-1].until) {
			if s.until.After(merged[n-1].until) {
				merged[n-1].until = s.until
			}
			continue
		}
		merged = append(merged, s)
	}
	var windows []span
	// Fixed UTC grid anchored at 1970-01-01T00:00Z, including before the epoch.
	seconds := int64(width / time.Second)
	for _, s := range merged {
		for from := s.from; from.Before(s.until); {
			offset := (from.Unix()%seconds + seconds) % seconds
			until := time.Unix(from.Unix()-offset+seconds, 0).UTC()
			if s.until.Before(until) {
				until = s.until
			}
			windows = append(windows, span{from, until})
			from = until
		}
	}
	slices.Reverse(windows)
	return windows
}
