package board

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/criterionresults"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// CriterionResultsReader computes a criterion's per-version results.
// criterionresults.Reader is the one the MCP tool criterion_results reads
// through.
type CriterionResultsReader interface {
	Read(context.Context, criterionresults.Query) (criterionresults.Results, error)
}

// WithCriterionResults adds GET /criteria/{key}/results and the redirect from
// GET /criteria/{key}. It takes effect with WithCriteria.
func WithCriterionResults(reader CriterionResultsReader) Option {
	return func(s *server) { s.criterionResults = reader }
}

var (
	criterionPeriodLabels = map[string]string{"all": "전체", "month": "이번 달", "quarter": "최근 3개월"}
	criterionEventLabels  = map[string]string{
		"pending": "관찰 중", "not_entered": "미진입", "stopped": "손절", "tp1_then_stop": "1차 익절 후 손절",
		"tp1_then_tp2": "1·2차 익절", "deadline_exit": "기한 청산", "unknown": "결과 알 수 없음",
	}
	criterionTripLabels = map[string]string{"open": "보유", "closed": "청산", "not_filled": "미체결", "unresolved": "확인 안 됨"}
)

type criterionResultsPage struct {
	Key, From string
	Periods   []journalChoice
	Versions  []int
	Rows      []criterionCompareRow
	Changes   []criterionChangeRow
}

type criterionCompareRow struct {
	Label string
	Cells []string
}

type criterionChangeRow struct {
	Field string
	Cells []criterionChangeCell
}

// criterionChangeCell is one version's value of a rule field. Changed marks a
// value that differs from the version before it.
type criterionChangeCell struct {
	Value   string
	Changed bool
}

// criterionResultsRedirect sends an old results link to its new path, keeping
// the query string.
func (s server) criterionResultsRedirect(w http.ResponseWriter, r *http.Request) {
	target := "/criteria/" + url.PathEscape(r.PathValue("key")) + "/results"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s server) criterionResultsPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	identity, ok := auth.IdentityFrom(r.Context())
	if !ok || strings.TrimSpace(identity.Email) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	results, err := s.criterionResults.Read(r.Context(), criterionresults.Query{
		Owner: auth.PrincipalKey(identity.Email), Key: r.PathValue("key"), Period: r.URL.Query().Get("period"),
	})
	switch {
	case errors.Is(err, predictions.CriterionNotFound), errors.Is(err, predictions.CriterionInvalidArgument):
		http.NotFound(w, r)
	case err != nil:
		s.render(w, r, "error", "매매 기준 결과를 불러오지 못했습니다.", http.StatusServiceUnavailable)
	default:
		s.render(w, r, "criterion-results", newCriterionResultsPage(results), http.StatusOK)
	}
}

func newCriterionResultsPage(results criterionresults.Results) criterionResultsPage {
	page := criterionResultsPage{Key: results.Key,
		Periods: journalOptions(criterionresults.Periods, journalLabelLookup(criterionPeriodLabels), results.Period, "")}
	if results.From != nil {
		page.From = results.From.In(kst).Format("2006-01-02")
	}
	versions := results.Versions
	for _, v := range versions {
		page.Versions = append(page.Versions, v.Version)
	}
	row := func(label string, cell func(criterionresults.Version) string) {
		out := criterionCompareRow{Label: label}
		for _, v := range versions {
			out.Cells = append(out.Cells, cell(v))
		}
		page.Rows = append(page.Rows, out)
	}
	count := func(label string, n func(criterionresults.Version) int) {
		row(label, func(v criterionresults.Version) string { return strconv.Itoa(n(v)) })
	}

	row("상태", func(v criterionresults.Version) string { return v.State })
	row("저장 시각", func(v criterionresults.Version) string { return practiceTime(v.CreatedAt) })
	row("strategy_id", func(v criterionresults.Version) string { return v.StrategyID })

	count("연습 건수", func(v criterionresults.Version) int { return v.Practice.Count })
	for _, event := range criterionresults.PracticeEvents {
		count("연습 · "+criterionEventLabels[event], func(v criterionresults.Version) int { return v.Practice.Outcomes[event] })
	}
	row("연습 평균 R (비용 차감)", func(v criterionresults.Version) string {
		return criterionR(v.Practice.AverageR, v.Practice.Count)
	})
	count("연습 R 알 수 없음", func(v criterionresults.Version) int { return v.Practice.UnknownR })

	journalRows := func(prefix string, totals func(criterionresults.Version) criterionresults.Totals) {
		count(prefix+" 건수", func(v criterionresults.Version) int { return totals(v).Count })
		row(prefix+" 승률", func(v criterionresults.Version) string {
			t := totals(v)
			return criterionPercent(t.WinRate, t.Count)
		})
		row(prefix+" 평균 R", func(v criterionresults.Version) string {
			t := totals(v)
			return criterionR(t.AverageR, t.Count)
		})
		count(prefix+" R 알 수 없음", func(v criterionresults.Version) int { return totals(v).UnknownR })
	}
	journalRows("일지", func(v criterionresults.Version) criterionresults.Totals { return v.Journal.Totals })
	var currencies, mockCurrencies []string
	for _, v := range versions {
		for _, c := range v.Journal.Currencies {
			currencies = append(currencies, c.Currency)
		}
		for _, c := range v.Mock.Currencies {
			mockCurrencies = append(mockCurrencies, c.Currency)
		}
	}
	slices.Sort(currencies)
	slices.Sort(mockCurrencies)
	for _, currency := range slices.Compact(currencies) {
		of := func(v criterionresults.Version) criterionresults.CurrencyTotals {
			for _, c := range v.Journal.Currencies {
				if c.Currency == currency {
					return c
				}
			}
			return criterionresults.CurrencyTotals{}
		}
		journalRows("일지 "+currency, func(v criterionresults.Version) criterionresults.Totals { return of(v).Totals })
		row("일지 "+currency+" 손익", func(v criterionresults.Version) string {
			c := of(v)
			return criterionPnL(c.PnL, c.Count, c.UnknownPnL)
		})
	}

	row("모의 체결", func(v criterionresults.Version) string { return criterionMockFills(v.Mock) })
	for _, state := range []string{"open", "closed", "not_filled", "unresolved"} {
		row("모의 · "+criterionTripLabels[state], func(v criterionresults.Version) string {
			if v.Mock.Status != criterionresults.MockOK {
				return "—"
			}
			return strconv.Itoa(v.Mock.States[state])
		})
	}
	for _, currency := range slices.Compact(mockCurrencies) {
		row("모의 "+currency+" 손익", func(v criterionresults.Version) string {
			for _, c := range v.Mock.Currencies {
				if c.Currency == currency {
					return criterionPnL(c.PnL, c.Closed, c.UnknownPnL)
				}
			}
			return "—"
		})
	}
	page.Changes = criterionChangeRows(versions)
	return page
}

// criterionR writes an average. With rows but nothing to average it is unknown,
// never zero.
func criterionR(r *string, count int) string {
	switch {
	case r != nil:
		return *r + "R"
	case count > 0:
		return "알 수 없음"
	}
	return "—"
}

func criterionPercent(share *string, count int) string {
	if share != nil {
		if n, ok := new(big.Rat).SetString(*share); ok {
			return n.Mul(n, big.NewRat(100, 1)).FloatString(2) + "%"
		}
	}
	if count > 0 {
		return "알 수 없음"
	}
	return "—"
}

func criterionPnL(pnl *string, count, unknown int) string {
	if count == 0 {
		return "—"
	}
	if pnl == nil {
		return "알 수 없음"
	}
	if unknown > 0 {
		return fmt.Sprintf("%s (손익 알 수 없음 %d건 제외)", *pnl, unknown)
	}
	return *pnl
}

func criterionMockFills(m criterionresults.Mock) string {
	switch {
	case m.Status == criterionresults.MockNoRunner:
		return "실행기 없음 (" + criterionresults.NoRunnerMessage + ")"
	case m.Status != criterionresults.MockOK || m.Fills == nil:
		return "확인 불가"
	}
	text := strconv.Itoa(*m.Fills) + "건"
	if m.Undated > 0 {
		text += fmt.Sprintf(" (시각 없는 %d건 제외)", m.Undated)
	}
	if m.Truncated {
		text += " (일부만 읽음)"
	}
	return text
}

// criterionChangeRows lists every rule field that changed between any two
// neighbouring versions, with each version's value.
func criterionChangeRows(versions []criterionresults.Version) []criterionChangeRow {
	var fields []string
	for _, v := range versions {
		for _, c := range v.Changes {
			fields = append(fields, c.Field)
		}
	}
	slices.Sort(fields)
	var out []criterionChangeRow
	for _, field := range slices.Compact(fields) {
		row := criterionChangeRow{Field: field}
		for _, v := range versions {
			cell := criterionChangeCell{Value: v.Fields[field]}
			if cell.Value == "" {
				cell.Value = "—"
			}
			cell.Changed = slices.ContainsFunc(v.Changes, func(c criterionresults.Change) bool { return c.Field == field })
			row.Cells = append(row.Cells, cell)
		}
		out = append(out, row)
	}
	return out
}
