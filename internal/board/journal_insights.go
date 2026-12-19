package board

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type journalCycleStore interface {
	ReadTradeJournalCycle(context.Context, string) (predictions.TradeJournalCycle, error)
	AppendTradeJournalCycle(context.Context, string, predictions.TradeJournalCycleAction) error
}

func (s server) journalInsightsOwner(w http.ResponseWriter, r *http.Request) (string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	return s.journalOwner(w, r)
}

func (s server) journalDashboardPage(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.journalInsightsOwner(w, r)
	if !ok {
		return
	}
	now := time.Now().In(kst)
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, kst)
	period := r.URL.Query().Get("period")
	var start time.Time
	switch period {
	case "", "month":
		period, start = "month", month
	case "quarter":
		start = month.AddDate(0, -2, 0)
	case "all":
	default:
		http.NotFound(w, r)
		return
	}
	entries, err := s.journal.ListTradeJournalEntries(r.Context(), owner)
	if err != nil {
		http.Error(w, "거래 일지를 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	s.render(w, r, "journal-dashboard", struct {
		Period     string
		Currencies []journalCurrencyView
	}{period, journalDashboard(entries, start, now)}, http.StatusOK)
}

type journalCycleRuleView struct {
	Index      int
	Text, Mark string
}

type journalPastCycleView struct {
	Closed   string
	Summary  string
	EntryIDs []int64
	Rules    []journalCycleRuleView
}

func (s server) journalAnalysisPage(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.journalInsightsOwner(w, r)
	if !ok {
		return
	}
	regime := r.URL.Query().Get("regime")
	if regime != "" && !slices.Contains(predictions.TradeJournalRegimes(), regime) {
		http.NotFound(w, r)
		return
	}
	entries, err := s.journal.ListTradeJournalEntries(r.Context(), owner)
	if err != nil {
		http.Error(w, "거래 일지를 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	var nonEntries []predictions.TradeJournalNonEntry
	if store, ok := s.journal.(journalNonEntryStore); ok {
		nonEntries, err = store.ListTradeJournalNonEntries(r.Context(), owner)
		if err != nil {
			http.Error(w, "미진입 기록을 불러오지 못했습니다.", http.StatusServiceUnavailable)
			return
		}
	}
	page := struct {
		Setups              []journalSetupAnalysisRow
		Regimes             []journalChoice
		ShowCycle, CanClose bool
		Revision            int64
		Rules               []journalCycleRuleView
		Pending             []int64
		Past                []journalPastCycleView
	}{
		Setups:  journalSetupAnalysis(entries, nonEntries, regime),
		Regimes: journalOptions(predictions.TradeJournalRegimes(), journalLabelLookup(journalRegimeLabels), regime, "전체"),
	}
	if store, ok := s.journal.(journalCycleStore); ok {
		cycle, err := store.ReadTradeJournalCycle(r.Context(), owner)
		if err != nil {
			http.Error(w, "복기 주기를 불러오지 못했습니다.", http.StatusServiceUnavailable)
			return
		}
		page.ShowCycle, page.Revision = true, cycle.Revision
		page.Pending = cycle.PendingEntries(entries)
		page.CanClose = len(page.Pending) == predictions.TradeJournalCycleSize
		for i := range 3 {
			rule := journalCycleRuleView{Index: i + 1}
			if i < len(cycle.Rules) {
				rule.Text = cycle.Rules[i]
			}
			page.Rules = append(page.Rules, rule)
		}
		for _, closed := range cycle.Past {
			view := journalPastCycleView{Closed: practiceTime(closed.ClosedAt), Summary: closed.Summary, EntryIDs: closed.EntryIDs}
			for i, rule := range closed.Rules {
				mark := "✕"
				if closed.Met[i] {
					mark = "✓"
				}
				view.Rules = append(view.Rules, journalCycleRuleView{Text: rule, Mark: mark})
			}
			page.Past = append(page.Past, view)
		}
	}
	s.render(w, r, "journal-analysis", page, http.StatusOK)
}

func (s server) journalCycleAct(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.journalInsightsOwner(w, r)
	if !ok {
		return
	}
	store, ok := s.journal.(journalCycleStore)
	if !ok || !sameOrigin(r) {
		http.NotFound(w, r)
		return
	}
	badRequest := func() { http.Error(w, "복기 주기 입력값을 확인하세요.", http.StatusBadRequest) }
	r.Body = http.MaxBytesReader(w, r.Body, maxPositionForm)
	if err := r.ParseForm(); err != nil {
		badRequest()
		return
	}
	revision, err := strconv.ParseInt(form(r, "revision"), 10, 64)
	if err != nil || revision < 0 {
		badRequest()
		return
	}
	action := predictions.TradeJournalCycleAction{Revision: revision}
	switch form(r, "action") {
	case "rules":
		for i := 1; i <= 3; i++ {
			if rule := strings.TrimSpace(form(r, "rule_"+strconv.Itoa(i))); rule != "" {
				action.Rules = append(action.Rules, rule)
			}
		}
	case "close":
		action.Close, action.Summary = true, strings.TrimSpace(form(r, "summary"))
		for _, raw := range r.PostForm["entry_id"] {
			id, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || id <= 0 {
				badRequest()
				return
			}
			action.EntryIDs = append(action.EntryIDs, id)
		}
		for i := 1; i <= 3; i++ {
			mark := form(r, "met_"+strconv.Itoa(i))
			if mark == "" {
				continue
			}
			if len(action.Met) != i-1 || (mark != "yes" && mark != "no") {
				badRequest()
				return
			}
			action.Met = append(action.Met, mark == "yes")
		}
	default:
		badRequest()
		return
	}
	switch err := store.AppendTradeJournalCycle(r.Context(), owner, action); {
	case err == nil:
		http.Redirect(w, r, "/journal/analysis", http.StatusSeeOther)
	case errors.Is(err, predictions.ErrTradeJournalConflict):
		http.Error(w, "복기 주기가 바뀌었습니다. 분석 화면을 새로고침하세요.", http.StatusConflict)
	case errors.Is(err, predictions.ErrInvalid):
		http.Error(w, "복기 규칙, 달성 여부와 한 줄 요약을 확인하세요.", http.StatusUnprocessableEntity)
	default:
		http.Error(w, "복기 주기를 저장하지 못했습니다.", http.StatusServiceUnavailable)
	}
}
