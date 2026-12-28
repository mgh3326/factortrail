package board

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"golang.org/x/sync/errgroup"
)

const (
	quizListReads        = 4
	quizListStep         = 20
	quizScoreUnavailable = "공개됨 · 점수를 불러오지 못했습니다."
)

type quizListParams struct {
	tab, symbol, tf, status, sort string
	show                          int
	recommend                     bool
	address                       url.Values
}

type quizListOption struct {
	Value, Label string
	Selected     bool
}

type quizListFilter struct {
	Name, Label string
	Options     []quizListOption
}

type quizListTab struct {
	Key, Label, URL, Empty string
	Count, FilteredCount   int
}

type quizListRow struct {
	ID                                                                     int64
	ItemCount                                                              int
	Prompt, Symbol, TFText, Cutoff, Author, Status, Action, Recommendation string
	Deadline                                                               string
	CutoffAt                                                               time.Time
	FirstHitPrices                                                         [][3]string
	ArchiveReason                                                          string
	ReplacedBy                                                             *int64
	// Mark picks the status icon: open, partial, full or revealed. Muted rows
	// are revealed or archived. Main is the page's one dark row action.
	Mark        string
	Muted, Main bool
	Score       *quizListScoreCounts
}

type quizListScoreCounts struct{ Correct, Total, Missing int }

type quizListPage struct {
	Tabs                                []quizListTab
	Selected                            quizListTab
	Filters                             []quizListFilter
	Rows, Answered                      []quizListRow
	CountText, Empty, ClearURL, MoreURL string
	MoreCount, MainCount                int
	SymbolOrTF, ShowTools, ToolsOpen    bool
	OtherTabs                           []quizListTab
}

var quizArchiveReasons = []quizListOption{
	{Value: "repeat", Label: "반복"},
	{Value: "replaced", Label: "새 문제로 바뀜"},
	{Value: "outdated", Label: "오래됨"},
	{Value: "operator_request", Label: "요청으로 정리"},
}

func quizListStatusOptions(tab string) []quizListOption {
	switch tab {
	case "open":
		return []quizListOption{{Value: "open", Label: "답하지 않음"}, {Value: "answered", Label: "답함"}}
	case "archived":
		return quizArchiveReasons
	default:
		return nil
	}
}

func quizListSortOptions(tab string) []quizListOption {
	options := []quizListOption{{Value: "new", Label: "최신순"}, {Value: "old", Label: "오래된 순"}}
	if tab == "open" {
		return append([]quizListOption{{Value: "todo", Label: "풀 순서"}}, options...)
	}
	return options
}

func parseQuizListParams(query url.Values) (quizListParams, bool) {
	p := quizListParams{tab: "open", symbol: query.Get("symbol"), tf: query.Get("tf"), status: query.Get("status"), show: quizListStep}
	if query.Has("tab") {
		p.tab = query.Get("tab")
		if p.tab != "revealed" && p.tab != "archived" {
			return p, false
		}
	}
	statusOptions := quizListStatusOptions(p.tab)
	sortOptions := quizListSortOptions(p.tab)
	contains := func(options []quizListOption, value string) bool {
		return slices.ContainsFunc(options, func(o quizListOption) bool { return o.Value == value })
	}
	// The form submits an empty status value for "all".
	if query.Has("status") && (len(statusOptions) == 0 || p.status != "" && !contains(statusOptions, p.status)) {
		return p, false
	}
	p.sort = sortOptions[0].Value
	if query.Has("sort") {
		p.sort = query.Get("sort")
		if !contains(sortOptions, p.sort) {
			return p, false
		}
	}
	if query.Has("show") {
		raw := query.Get("show")
		show, err := strconv.Atoi(raw)
		if err != nil || show < quizListStep || show%quizListStep != 0 || strconv.Itoa(show) != raw {
			return p, false
		}
		p.show = show
	}
	p.address = url.Values{}
	for _, key := range []string{"tab", "symbol", "tf", "status", "sort"} {
		if query.Has(key) {
			p.address.Set(key, query.Get(key))
		}
	}
	p.recommend = p.tab == "open" && !query.Has("symbol") && !query.Has("tf") && !query.Has("status") && !query.Has("sort")
	return p, true
}

func quizListURL(tab, symbol, tf string) string {
	query := url.Values{}
	if tab != "open" {
		query.Set("tab", tab)
	}
	if symbol != "" {
		query.Set("symbol", symbol)
	}
	if tf != "" {
		query.Set("tf", tf)
	}
	u := url.URL{Path: "/quiz", RawQuery: query.Encode()}
	return u.String()
}

func buildQuizList(questions []predictions.QuizSummary, p quizListParams) quizListPage {
	if len(questions) == 0 {
		return quizListPage{Empty: "아직 문제가 없습니다"}
	}
	tabs := []quizListTab{
		{Key: "open", Label: "풀 문제", Empty: "지금 풀 문제가 없습니다"},
		{Key: "revealed", Label: "푼 문제", Empty: "아직 푼 문제가 없습니다"},
		{Key: "archived", Label: "보관함", Empty: "보관한 문제가 없습니다"},
	}
	symbols, timeframes := map[string]struct{}{}, map[string]struct{}{}
	var main, answered []predictions.QuizSummary
	hasFilter := p.symbol != "" || p.tf != "" || p.status != ""
	for _, q := range questions {
		symbols[q.Symbol], timeframes[q.TF] = struct{}{}, struct{}{}
		tab, status := &tabs[0], "open"
		switch {
		case q.Archive != nil:
			tab, status = &tabs[2], q.Archive.Reason
		case q.RevealedAt != nil:
			tab, status = &tabs[1], ""
		case q.AnsweredItems > 0:
			status = "answered"
		}
		tab.Count++
		if (p.symbol != "" && q.Symbol != p.symbol) || (p.tf != "" && q.TF != p.tf) {
			continue
		}
		tab.FilteredCount++
		if tab.Key != p.tab || (p.status != "" && status != p.status) {
			continue
		}
		if tab.Key == "open" && quizFullyAnswered(q) {
			answered = append(answered, q)
		} else {
			main = append(main, q)
		}
	}

	page := quizListPage{Tabs: tabs, MainCount: len(main), SymbolOrTF: p.symbol != "" || p.tf != ""}
	for i := range tabs {
		tab := &tabs[i]
		tab.URL = quizListURL(tab.Key, p.symbol, p.tf)
		if tab.Key == p.tab {
			page.Selected = *tab
		} else if tab.FilteredCount > 0 {
			page.OtherTabs = append(page.OtherTabs, *tab)
		}
	}
	page.Filters = quizListFilters(p, symbols, timeframes)
	page.ShowTools = page.Selected.Count > 0 || hasFilter
	page.ToolsOpen = hasFilter || p.sort != quizListSortOptions(p.tab)[0].Value
	count := len(main) + len(answered)
	page.CountText = fmt.Sprintf("모두 %d개", count)
	if hasFilter {
		page.CountText = fmt.Sprintf("거른 결과 %d개", count)
	}
	if count == 0 {
		page.Empty = page.Selected.Empty
		if hasFilter {
			page.Empty = "조건에 맞는 문제가 없습니다"
			page.ClearURL = quizListURL(p.tab, "", "")
		}
		return page
	}

	byID := func(a, b predictions.QuizSummary) int {
		if p.sort == "old" {
			return cmp.Compare(a.ID, b.ID)
		}
		return cmp.Compare(b.ID, a.ID)
	}
	slices.SortFunc(answered, byID)
	now := nowFunc()
	var places map[int64]quizPlace
	if p.sort == "todo" {
		places = quizPlaces(questions)
		slices.SortFunc(main, quizTodoCompare)
		quizOrderSets(main, places)
		quizOrderSets(answered, places)
		// Keep the usual order, including sets, for ties and inactive deadlines.
		due := func(q predictions.QuizSummary) int64 {
			if q.AnswerUntil != nil && q.AnswerUntil.After(now) {
				return q.AnswerUntil.UnixMicro()
			}
			return math.MaxInt64
		}
		slices.SortStableFunc(main, func(a, b predictions.QuizSummary) int { return cmp.Compare(due(a), due(b)) })
	} else {
		slices.SortFunc(main, byID)
	}

	visible := min(p.show, len(main))
	for _, q := range main[:visible] {
		page.Rows = append(page.Rows, newQuizListRow(q, false, now))
	}
	for _, q := range answered {
		page.Answered = append(page.Answered, newQuizListRow(q, true, now))
	}
	if p.recommend && visible > 0 {
		page.Rows[0].Recommendation = "아직 답하지 않은 가장 새 문제"
		if place, ok := places[main[0].ID]; ok {
			page.Rows[0].Recommendation = "순서대로 풀 문제 · " + place.String()
		}
		if q := main[0]; q.AnsweredItems > 0 {
			page.Rows[0].Recommendation = fmt.Sprintf("답하다 만 문제 · %d문항 남음", q.ItemCount-q.AnsweredItems)
		}
		if q := main[0]; q.AnswerUntil != nil && q.AnswerUntil.After(now) {
			page.Rows[0].Recommendation = "답 기한이 가장 가까운 문제"
		}
	}
	switch {
	case p.recommend && visible > 0:
		page.Rows[0].Main = true
	case len(main) == 0 && len(page.Answered) > 0:
		page.Answered[0].Main = true
	}
	if visible < len(main) {
		page.MoreCount = min(quizListStep, len(main)-visible)
		next := maps.Clone(p.address)
		next.Set("show", strconv.Itoa(p.show+quizListStep))
		u := url.URL{Path: "/quiz", RawQuery: next.Encode(), Fragment: fmt.Sprintf("quiz-%d", main[visible].ID)}
		page.MoreURL = u.String()
	}
	return page
}

func quizAnswerTime(q predictions.QuizSummary) time.Time {
	if q.LastAnsweredAt != nil {
		return *q.LastAnsweredAt
	}
	return time.Time{}
}

func quizListFilters(p quizListParams, symbols, timeframes map[string]struct{}) []quizListFilter {
	distinct := func(values map[string]struct{}, labels map[string]string) []quizListOption {
		options := []quizListOption{{Label: "모두"}}
		for _, value := range slices.Sorted(maps.Keys(values)) {
			if value != "" {
				options = append(options, quizListOption{Value: value, Label: quizText(labels, value)})
			}
		}
		return options
	}
	var filters []quizListFilter
	add := func(name, label, selected string, options []quizListOption) {
		for i := range options {
			options[i].Selected = options[i].Value == selected
		}
		filters = append(filters, quizListFilter{Name: name, Label: label, Options: options})
	}
	add("symbol", "종목", p.symbol, distinct(symbols, nil))
	add("tf", "봉 단위", p.tf, distinct(timeframes, quizTFText))
	if options := quizListStatusOptions(p.tab); len(options) != 0 {
		label := "상태"
		if p.tab == "archived" {
			label = "이유"
		}
		add("status", label, p.status, append([]quizListOption{{Label: "모두"}}, options...))
	}
	add("sort", "순서", p.sort, quizListSortOptions(p.tab))
	return filters
}

// quizProgressWords says how far the reader is with a question and what to do
// with it next.
func quizProgressWords(revealed bool, answered, items int) (status, action string) {
	switch {
	case revealed:
		return "공개됨", "결과 보기"
	case answered > 0:
		return fmt.Sprintf("답함(%d/%d문항)", answered, items), "이어서 풀기"
	}
	return "답하지 않음", "풀기"
}

func newQuizListRow(q predictions.QuizSummary, fullyAnswered bool, now time.Time) quizListRow {
	row := quizListRow{ID: q.ID, Prompt: q.Prompt, Symbol: q.Symbol, TFText: quizText(quizTFText, q.TF),
		Author: q.Blind().Author, Cutoff: quizBarTime(q.CutoffAt), CutoffAt: q.CutoffAt, ItemCount: q.ItemCount}
	if q.AnswerUntil != nil {
		if q.AnswerUntil.Before(now) {
			row.Deadline = "기한 지남"
		} else if quizIsOpen(q) && !fullyAnswered {
			row.Deadline = quizDeadlineText(*q.AnswerUntil, now)
		}
	}
	row.Status, row.Action = quizProgressWords(q.RevealedAt != nil, q.AnsweredItems, q.ItemCount)
	row.Mark, row.Muted = "open", q.RevealedAt != nil || q.Archive != nil
	switch {
	case q.RevealedAt != nil:
		row.Mark = "revealed"
	case q.AnsweredItems >= q.ItemCount && q.AnsweredItems > 0:
		row.Mark = "full"
	case q.AnsweredItems > 0:
		row.Mark = "partial"
	}
	if fullyAnswered {
		row.Action = "답 확인하기"
	}
	if q.Archive != nil {
		row.Action = "열기"
		for _, reason := range quizArchiveReasons {
			if reason.Value == q.Archive.Reason {
				row.ArchiveReason = reason.Label
				break
			}
		}
		row.ReplacedBy = q.Archive.ReplacedBy
	}
	for _, levels := range q.FirstHitLevels {
		// Each price stays with its name when the line wraps.
		row.FirstHitPrices = append(row.FirstHitPrices, [3]string{"진입 " + quizPrice(levels.Entry), "손절 " + quizPrice(levels.Stop), "목표 " + quizPrice(levels.Target)})
	}
	return row
}

func (s server) quizList(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	params, ok := parseQuizListParams(query)
	if err != nil || !ok {
		http.Error(w, "알 수 없는 문제 목록 조건입니다.", http.StatusBadRequest)
		return
	}
	questions, err := s.quiz.ListQuizBoardQuestions(r.Context())
	if err != nil {
		http.Error(w, "문제 목록을 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	page := buildQuizList(questions, params)
	if params.tab == "revealed" {
		var group errgroup.Group
		group.SetLimit(quizListReads)
		for i := range page.Rows {
			group.Go(func() error {
				row := &page.Rows[i]
				detail, err := s.quiz.QuizQuestionByID(r.Context(), row.ID)
				if err != nil {
					row.Status = quizScoreUnavailable
					return nil
				}
				row.Score = quizListScore(detail.View().Items)
				return nil
			})
		}
		_ = group.Wait()
	}
	s.render(w, r, "quiz-list", page, http.StatusOK)
}

func quizListScore(items []predictions.QuizItemView) *quizListScoreCounts {
	score := &quizListScoreCounts{Total: len(items)}
	for _, item := range items {
		answer, ok := quizScoredAnswer(item)
		if !ok {
			score.Missing++
		} else if answer.Result == predictions.ResultCorrect {
			score.Correct++
		}
	}
	return score
}

func quizOpen(w http.ResponseWriter, r *http.Request) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	raw := values.Get("no")
	id, numberErr := strconv.ParseInt(raw, 10, 64)
	if err != nil || numberErr != nil || id <= 0 || strings.Trim(raw, "0123456789") != "" {
		http.Error(w, "문제 번호는 양의 정수여야 합니다.", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/quiz/%d", id), http.StatusSeeOther)
}
