package quizprefill

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/board"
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
		bounds, ok := board.QuizChartRangeFor(detail.View(), r.Now())
		if !ok {
			report.SkippedQuestions++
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
			width = chartapi.MaxSpan(24 * time.Hour)
		}
		plan = append(plan, seriesPlan{key: key, windows: splitWindows(spans, width)})
	}
	slices.SortFunc(plan, func(a, b seriesPlan) int {
		if n := strings.Compare(a.key.symbol, b.key.symbol); n != 0 {
			return n
		}
		return strings.Compare(string(a.key.interval), string(b.key.interval))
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
