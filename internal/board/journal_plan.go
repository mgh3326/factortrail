package board

import (
	"context"
	"math/big"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type journalOperatorReviewStore interface {
	SaveTradeJournalReview(context.Context, string, int64, int, predictions.TradeJournalOperatorReview) (predictions.TradeJournalEntry, error)
}

var journalRuleLabels = map[string]string{
	"plan_before_entry":  "진입 전에 계획을 세움",
	"stop_at_rule_spot":  "기준에 맞는 위치에 손절가를 둠",
	"r_at_least_1_5":     "계획 손익비 1.5R 이상",
	"size_within_budget": "허용 위험 한도 내 수량",
	"no_unplanned_add":   "계획 없는 추가 진입을 하지 않음",
	"no_chase":           "추격 진입을 하지 않음",
	"stop_not_delayed":   "손절을 미루지 않음",
}

var journalRuleStateLabels = map[string]string{
	"kept": "지킴", "broken": "어김", "not_applicable": "해당 없음",
}

type journalRuleView struct {
	Key, Label, Note string
	States           []journalChoice
}

func journalRuleViews(review *predictions.TradeJournalOperatorReview) []journalRuleView {
	var rules []journalRuleView
	for _, key := range predictions.TradeJournalRuleKeys {
		var check predictions.TradeJournalRuleCheck
		if review != nil {
			check = review.Checklist[key]
		}
		rules = append(rules, journalRuleView{Key: key, Label: journalRuleLabels[key], Note: check.Note,
			States: journalOptions(predictions.TradeJournalRuleStates, journalLabelLookup(journalRuleStateLabels), check.State, "미기록")})
	}
	return rules
}

func journalOperatorReviewFromForm(values url.Values) predictions.TradeJournalOperatorReview {
	review := predictions.TradeJournalOperatorReview{
		OneChange: strings.TrimSpace(values.Get("one_change")),
		Checklist: make(map[string]predictions.TradeJournalRuleCheck),
	}
	for _, key := range predictions.TradeJournalRuleKeys {
		state := values.Get("rule_" + key)
		note := strings.TrimSpace(values.Get("note_" + key))
		if state != "" || note != "" {
			review.Checklist[key] = predictions.TradeJournalRuleCheck{State: state, Note: note}
		}
	}
	return review
}

func journalPlanUpdateFromForm(values url.Values) *predictions.TradeJournalPlanSizing {
	if values.Get("capture_plan") != "1" {
		return nil
	}
	update := &predictions.TradeJournalPlanSizing{
		RiskPct: strings.TrimSpace(values.Get("plan_risk_pct")), PlannedR: strings.TrimSpace(values.Get("planned_r")),
	}
	for i := 1; i <= predictions.TradeJournalTPLevelsMax; i++ {
		price := strings.TrimSpace(values.Get("plan_price_" + strconv.Itoa(i)))
		weight := strings.TrimSpace(values.Get("plan_weight_" + strconv.Itoa(i)))
		if price != "" || weight != "" {
			update.EntryLevels = append(update.EntryLevels, predictions.TradeJournalTPLevel{Price: price, Weight: weight})
		}
	}
	return update
}

type journalPlanComparison struct {
	Label, Plan, Actual string
	Different           bool
}

func journalPlanComparisonRows(e predictions.TradeJournalEntry) []journalPlanComparison {
	p := e.Plan
	if p == nil {
		return nil
	}
	entry := p.EntryPrice
	if len(p.EntryLevels) > 0 {
		entry = journalTPText(p.EntryLevels)
	}
	quantity := p.Quantity
	if p.RiskPct != "" {
		quantity = p.RiskPct + "%"
	}
	actualR := predictions.DeriveTradeJournal(e).R
	actualRText := "—"
	if actualR != nil {
		actualRText = rrRounded(actualR) + "R"
	}
	plannedR, hasPlannedR := new(big.Rat).SetString(p.PlannedR)
	rDifferent := hasPlannedR && actualR != nil && plannedR.Cmp(actualR) != 0
	decimalEqual := func(a, b string) bool {
		if a == b {
			return true
		}
		av, aOK := new(big.Rat).SetString(a)
		bv, bOK := new(big.Rat).SetString(b)
		return aOK && bOK && av.Cmp(bv) == 0
	}
	quantityDifferent := p.Quantity != "" && !decimalEqual(p.Quantity, e.Quantity)
	levelsEqual := func(a, b predictions.TradeJournalTPLevel) bool {
		return decimalEqual(a.Price, b.Price) && decimalEqual(a.Weight, b.Weight)
	}
	plannedTags, actualTags := slices.Clone(p.SetupTags), slices.Clone(e.SetupTags)
	slices.Sort(plannedTags)
	slices.Sort(actualTags)
	actualEntry, hasActualEntry := new(big.Rat).SetString(e.EntryPrice)
	reference := p.ReferenceEntryPrice()
	entryDifferent := hasActualEntry && reference != nil && reference.Cmp(actualEntry) != 0
	return []journalPlanComparison{
		{"설정 태그", journalTagText(p.SetupTags), journalTagText(e.SetupTags), !slices.Equal(plannedTags, actualTags)},
		{"방향", journalSideLabels[p.Side], journalSideLabels[e.Side], p.Side != e.Side},
		{"진입가·구간", entry, e.EntryPrice, entryDifferent},
		{"최초 손절가", p.InitialStop, e.InitialStop, !decimalEqual(p.InitialStop, e.InitialStop)},
		{"목표가", journalTargetsText(p.Targets), journalTargetsText(e.Targets), !slices.EqualFunc(p.Targets, e.Targets, decimalEqual)},
		{"청산 분할", journalTPText(p.TPLevels), journalTPText(e.TPLevels), !slices.EqualFunc(p.TPLevels, e.TPLevels, levelsEqual)},
		{"수량·위험 비율", quantity, e.Quantity, quantityDifferent},
		{"R", p.PlannedR, actualRText, rDifferent},
	}
}

var journalFlagLabels = map[predictions.TradeJournalFlagKey]string{
	predictions.JournalChase:        "추격 진입",
	predictions.JournalLateStop:     "손절 지연",
	predictions.JournalOversize:     "위험 한도 초과",
	predictions.JournalUnplannedAdd: "계획 없는 추가 진입",
}

var journalFlagChecklistKeys = map[predictions.TradeJournalFlagKey]string{
	predictions.JournalChase:        "no_chase",
	predictions.JournalLateStop:     "stop_not_delayed",
	predictions.JournalOversize:     "size_within_budget",
	predictions.JournalUnplannedAdd: "no_unplanned_add",
}

var journalFlagStateLabels = map[predictions.TradeJournalFlagState]string{
	predictions.JournalFlagRaised:  "기준 위반",
	predictions.JournalFlagClear:   "위반 없음",
	predictions.JournalFlagUnknown: "판단할 수 없음",
}

var journalFlagReasons = map[string]string{
	"no_plan":                  "계획 없음",
	"late_plan":                "계획이 진입 뒤에 기록됨",
	"missing_fields":           "비교에 필요한 기록이 없음",
	"open_trade":               "아직 청산되지 않음",
	"covered_by_unplanned_add": "수량 초과분은 계획 없는 추가 진입에 반영됨",
	"side_mismatch":            "계획과 실제 방향이 다름",
}

var journalFlagNumbers = []struct{ key, label string }{
	{"entry_price", "실제 진입가"},
	{"planned_entry_edge", "계획 진입가 경계"},
	{"planned_reference", "계획 기준 진입가"},
	{"price_tolerance", "가격 허용 오차"},
	{"exit_price", "실제 청산가"},
	{"planned_stop", "계획 최초 손절가"},
	{"quantity", "실제 수량"},
	{"quantity_limit", "허용 수량"},
	{"actual_loss", "실제 기록 기준 손절 시 손실액"},
	{"loss_at_planned_quantity", "계획 수량 기준 손절 시 손실액"},
	{"loss_limit", "허용 손실액"},
	{"planned_risk_pct", "계획 위험 비율 (%)"},
	{"risk_pct_limit", "허용 위험 비율 (%)"},
}

type journalFlagView struct {
	Label, State, Reason, Numbers string
	Disagrees                     bool
}

func journalFlagViews(entry predictions.TradeJournalEntry) []journalFlagView {
	var views []journalFlagView
	for _, flag := range predictions.EvaluateTradeJournalFlags(entry) {
		view := journalFlagView{
			Label: journalFlagLabels[flag.Key], State: journalFlagStateLabels[flag.State], Reason: journalFlagReasons[flag.Reason],
		}
		if review := entry.OperatorReview; review != nil {
			view.Disagrees = flag.State == predictions.JournalFlagRaised && review.Checklist[journalFlagChecklistKeys[flag.Key]].State == "kept"
		}
		var numbers []string
		for _, number := range journalFlagNumbers {
			if value, ok := flag.Numbers[number.key]; ok {
				numbers = append(numbers, number.label+" "+value)
			}
		}
		view.Numbers = strings.Join(numbers, " · ")
		views = append(views, view)
	}
	return views
}

func journalPauseLabels(entries []predictions.TradeJournalEntry) []string {
	var labels []string
	for _, key := range predictions.TradeJournalPauseFlags(entries) {
		labels = append(labels, journalFlagLabels[key])
	}
	return labels
}

const journalPauseLoadError = "거래 일지 기록을 불러오지 못해 반복 위반으로 인한 잠시 멈춤을 확인할 수 없습니다."

func (s server) loadJournalPause(ctx context.Context, owner string) ([]string, error) {
	entries, err := s.journal.ListTradeJournalEntries(ctx, owner)
	if err != nil {
		return nil, err
	}
	return journalPauseLabels(entries), nil
}
