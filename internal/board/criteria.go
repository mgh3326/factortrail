package board

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type CriteriaStore interface {
	ListCriteria(context.Context) ([]predictions.CriterionVersion, error)
	SaveCriterion(context.Context, predictions.CriterionDraft) (predictions.CriterionVersion, error)
}

func WithCriteria(store CriteriaStore) Option {
	return func(s *server) { s.criteria = store }
}

func (s server) criteriaPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	items, err := s.criteria.ListCriteria(r.Context())
	if err != nil {
		s.render(w, r, "error", "매매 기준을 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	s.render(w, r, "criteria", items, http.StatusOK)
}

func practiceCriterionURL(kind, market, symbol, tf string) string {
	if kind == predictions.PracticeChannelTouch || kind == predictions.PracticeChannelRetest {
		kind = "channel"
	}
	// Legacy practice kinds may have no exact match in the criteria vocabulary.
	if !predictions.ValidCriterionConcept(kind) {
		kind = ""
	}
	values := url.Values{"concept": {kind}, "market": {market}, "symbol": {symbol}, "tf": {tf}}
	return "/criteria/new?" + values.Encode()
}

type criterionFormPage struct {
	Values               url.Values
	Concepts, Timeframes []string
	Error                string
}

func (s server) criterionForm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	identity, ok := auth.IdentityFrom(r.Context())
	if !ok || strings.TrimSpace(identity.Email) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	page := criterionFormPage{Concepts: predictions.CriterionConcepts(), Timeframes: predictions.CriterionTimeframes()}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		q := r.URL.Query()
		page.Values = url.Values{
			"concept": {q.Get("concept")}, "market": {q.Get("market")},
			"symbols": {q.Get("symbol")}, "tf": {q.Get("tf")}, "state": {"draft"},
			// The operator chooses all rules and the risk budget.
		}
		s.render(w, r, "criterion-form", page, http.StatusOK)
		return
	}
	site := r.Header.Get("Sec-Fetch-Site")
	if !sameOrigin(r) || (site != "" && site != "same-origin") {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	// Percent encoding can triple the byte count. Validation still limits decoded fields.
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	page.Values = r.PostForm
	draft, err := criterionFromForm(page.Values)
	if err == nil {
		_, err = s.criteria.SaveCriterion(r.Context(), draft)
	}
	if err == nil {
		http.Redirect(w, r, "/criteria", http.StatusSeeOther)
		return
	}
	status := http.StatusUnprocessableEntity
	var code predictions.CriterionError
	if !errors.As(err, &code) {
		status = http.StatusServiceUnavailable
		code = predictions.CriterionStoreUnavailable
	}
	page.Error = criterionFormMessage(code)
	s.render(w, r, "criterion-form", page, status)
}

func criterionFromForm(values url.Values) (predictions.CriterionDraft, error) {
	market := values.Get("market")
	draft := predictions.CriterionDraft{
		Key: strings.TrimSpace(values.Get("key")), Concept: values.Get("concept"),
		Markets: []string{market}, WatchedSymbols: map[string][]string{market: criterionFormList(values.Get("symbols"))},
		Timeframes: criterionFormList(values.Get("tf")), EntryRule: values.Get("entry_rule"), StopRule: values.Get("stop_rule"),
		MockAccount: values.Get("mock_account"), State: values.Get("state"), Note: strings.TrimSpace(values.Get("note")),
		StopTrigger: values.Get("stop_trigger"), Partial: values.Get("partial"),
		StopBuffer: predictions.CriterionStopBuffer{Kind: values.Get("stop_buffer_kind")},
		Targets:    predictions.CriterionTargets{Kind: values.Get("target_kind")},
		Risk:       predictions.CriterionRisk{Kind: values.Get("risk_kind")},
		Conditions: predictions.CriterionConditions{
			AllowedStructures: criterionStructureList(values.Get("allowed_structures")),
			Direction:         values.Get("direction"),
		},
	}
	for _, field := range []struct {
		name string
		dest **float64
	}{{"min_r", &draft.Conditions.MinR}, {"min_box_height_pct", &draft.Conditions.MinBoxHeightPct}} {
		if raw := strings.TrimSpace(values.Get(field.name)); raw != "" {
			n, err := strconv.ParseFloat(raw, 64)
			if err != nil {
				return draft, predictions.CriterionInvalidConditions
			}
			*field.dest = &n
		}
	}
	if raw := strings.TrimSpace(values.Get("max_bars_between")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return draft, predictions.CriterionInvalidConditions
		}
		draft.Conditions.MaxBarsBetween = &n
	}
	for _, raw := range criterionFormList(values.Get("r_multiples")) {
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return draft, predictions.CriterionInvalidRules
		}
		draft.Targets.RMultiples = append(draft.Targets.RMultiples, n)
	}
	for _, raw := range criterionFormList(values.Get("projection_multiples")) {
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return draft, predictions.CriterionInvalidRules
		}
		draft.Targets.Multiples = append(draft.Targets.Multiples, n)
	}
	draft.Targets.Anchor = values.Get("projection_anchor")
	if raw := strings.TrimSpace(values.Get("stop_buffer_value")); raw != "" {
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return draft, predictions.CriterionInvalidRules
		}
		draft.StopBuffer.Value = n
	}
	for i := 1; i <= 5; i++ {
		suffix := strconv.Itoa(i)
		position := values.Get("ladder_position_" + suffix)
		raw := strings.TrimSpace(values.Get("ladder_weight_" + suffix))
		if position == "" && raw == "" {
			continue
		}
		weight, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return draft, predictions.CriterionInvalidRules
		}
		draft.EntryLadder = append(draft.EntryLadder, predictions.CriterionEntryLevel{Position: position, Weight: weight})
	}
	risk, err := strconv.ParseFloat(strings.TrimSpace(values.Get("risk_value")), 64)
	if err != nil {
		return draft, predictions.CriterionInvalidRisk
	}
	draft.Risk.Value = risk
	return draft.WithRuleDefaults(), nil
}

func criterionStructureList(raw string) []string {
	var structures []string
	for item := range strings.SplitSeq(raw, ",") {
		if item := strings.TrimSpace(item); item != "" {
			structures = append(structures, item)
		}
	}
	return structures
}

func criterionFormList(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r' })
}

func criterionFormMessage(code predictions.CriterionError) string {
	switch code {
	case predictions.CriterionInvalidConcept:
		return "매매 개념을 선택하세요."
	case predictions.CriterionInvalidMarketAccount:
		return "시장에 맞는 모의 계좌를 선택하세요."
	case predictions.CriterionInvalidConditions:
		return "조건의 숫자와 구조를 확인하세요."
	case predictions.CriterionInvalidRules:
		return "진입·손절·목표 규칙을 확인하세요. 반대편 수준을 선택할 때는 R 배수를 비워 두세요. 투영 배수와 기준점은 projection 목표에서만 입력하고, 분할 진입은 limit_at_level에서만 사용합니다."
	case predictions.CriterionInvalidRisk:
		return "위험 예산은 0보다 커야 하며, 계좌 비율은 1 이하여야 합니다."
	case predictions.CriterionInvalidState:
		return "상태를 선택하세요."
	case predictions.CriterionInvalidArgument:
		return "기준 키, 종목, 시간봉, 메모를 확인하세요."
	default:
		return "매매 기준을 저장하지 못했습니다."
	}
}
