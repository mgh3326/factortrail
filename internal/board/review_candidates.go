package board

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/topdown"
)

type reviewFilter struct {
	reviewWindow
	Higher, Lower, Direction, Kind string
}

func parseReviewFilter(q url.Values, now time.Time) (reviewFilter, bool) {
	local := now.In(kst)
	morning := time.Date(local.Year(), local.Month(), local.Day(), 9, 0, 0, 0, kst)
	f := reviewFilter{
		reviewWindow: reviewWindow{morning.Add(-12 * time.Hour).UTC(), morning.UTC()},
		Higher:       "4h", Lower: "1h", Direction: "both", Kind: "both",
	}
	if topdown.Step(reviewMarket, "15m") > 0 {
		f.Lower = "15m"
	}
	for _, field := range []struct {
		key string
		dst *time.Time
	}{{"from", &f.From}, {"to", &f.To}} {
		if value := q.Get(field.key); value != "" {
			at, err := time.Parse(time.RFC3339, value)
			if err != nil {
				at, err = time.ParseInLocation(practiceDateTime, value, kst)
			}
			if err != nil {
				return f, false
			}
			*field.dst = at.UTC()
		}
	}
	for _, field := range []struct {
		key string
		dst *string
	}{{"higher", &f.Higher}, {"lower", &f.Lower}, {"direction", &f.Direction}, {"kind", &f.Kind}} {
		if value := q.Get(field.key); value != "" {
			*field.dst = value
		}
	}
	high, low := topdown.Step(reviewMarket, f.Higher), topdown.Step(reviewMarket, f.Lower)
	return f, !f.From.After(f.To) && high > low && low > 0 &&
		(f.Direction == "both" || f.Direction == "long" || f.Direction == "short") &&
		(f.Kind == "both" || f.Kind == "fvg" || f.Kind == "ob")
}

type reviewRow struct {
	Symbol, Kind, State, Bottom, Top, Touch, Sweep, Wick, Close, Direction, URL string
}

type reviewCandidatesPage struct {
	reviewFilter
	FromText, ToText, Rule, Note string
	Timeframes                   []topdown.Timeframe
	BarLimit                     int
	Rows                         []reviewRow
	Failures                     []scanFailure
}

func (s server) reviewCandidatesPage(w http.ResponseWriter, r *http.Request) {
	now := nowFunc()
	query, err := url.ParseQuery(r.URL.RawQuery)
	filter, ok := parseReviewFilter(query, now)
	if err != nil || !ok {
		http.Error(w, "기간, 시간 단위 또는 필터를 확인하세요.", http.StatusBadRequest)
		return
	}
	key := reviewScanKey{reviewWindow: filter.reviewWindow, Higher: filter.Higher, Lower: filter.Lower,
		HigherClose: reviewClose(filter.To, now, topdown.Step(reviewMarket, filter.Higher)),
		LowerClose:  reviewClose(filter.To, now, topdown.Step(reviewMarket, filter.Lower))}
	scan, err := s.scanReview(r.Context(), key)
	if r.Context().Err() != nil {
		return
	}
	switch {
	case errors.Is(err, errReviewWindowTooWide):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case errors.Is(err, errReviewAllFailed):
		var reasons []string
		for _, failure := range scan.Failures {
			if !slices.Contains(reasons, failure.Reason) {
				reasons = append(reasons, failure.Reason)
				if len(reasons) == 3 {
					break
				}
			}
		}
		http.Error(w, err.Error()+"\n"+strings.Join(reasons, "\n"), http.StatusServiceUnavailable)
		return
	case errors.Is(err, errReviewBusy):
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	case err != nil:
		http.Error(w, "복기 후보를 읽지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	page := reviewCandidatesPage{reviewFilter: filter, Timeframes: topdown.Timeframes,
		FromText: filter.From.In(kst).Format(time.RFC3339Nano), ToText: filter.To.In(kst).Format(time.RFC3339Nano),
		Rule: reviewRule, BarLimit: maxReviewBars, Failures: scan.Failures, Note: scan.Note}
	matches := make([]symbolReviewCandidate, 0, len(scan.Items))
	for _, candidate := range scan.Items {
		if (filter.Kind == "both" || filter.Kind == candidate.Kind) &&
			(filter.Direction == "both" || (filter.Direction == "long") == candidate.Bull) {
			matches = append(matches, candidate)
		}
	}
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].Sweep.at.After(matches[j].Sweep.at) })
	for _, candidate := range matches {
		page.Rows = append(page.Rows, newReviewRow(candidate, filter.Lower))
	}
	s.render(w, r, "review-candidates-page", page, http.StatusOK)
}

func newReviewRow(c symbolReviewCandidate, lower string) reviewRow {
	showTime := func(at time.Time) string { return at.In(kst).Format("2006-01-02 15:04") + " KST" }
	row := reviewRow{Symbol: c.Symbol, Kind: "FVG", Direction: "숏", Touch: showTime(c.Touch), Sweep: showTime(c.Sweep.at),
		Bottom: exactDecimal(c.Bottom), Top: exactDecimal(c.Top), Wick: exactDecimal(c.Sweep.stop), Close: exactDecimal(c.Sweep.entry),
		URL: reviewPracticeLink(c.Symbol, lower, c.Sweep.at)}
	if c.Bull {
		row.Direction = "롱"
	}
	if c.Kind == "ob" {
		row.Kind, row.State = "OB", obStateText[c.State]
	} else if state, open := fvgOpenText(c.State); open {
		row.State = state
	} else {
		row.State = practiceLabels[c.State]
		if c.State == "inverted_retest" {
			row.State = "반대편 재접촉"
		}
	}
	return row
}

func reviewPracticeLink(symbol, tf string, sweep time.Time) string {
	start := sweep.Add(-topdown.Step(reviewMarket, tf)).In(kst).Format(practiceDateTime)
	return practiceWindowURL(reviewMarket, symbol, tf, "", 0, sweep) + "&start=" + url.QueryEscape(start)
}
