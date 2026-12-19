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
	actualPrice := e.EntryPrice
	if e.EntryPriceProvisional {
		actualPrice = ""
	}
	actualEntry, hasActualEntry := new(big.Rat).SetString(actualPrice)
	reference := p.ReferenceEntryPrice()
	entryDifferent := hasActualEntry && reference != nil && reference.Cmp(actualEntry) != 0
	return []journalPlanComparison{
		{"설정 태그", journalTagText(p.SetupTags), journalTagText(e.SetupTags), !slices.Equal(plannedTags, actualTags)},
		{"방향", journalSideLabels[p.Side], journalSideLabels[e.Side], p.Side != e.Side},
		{"진입가·구간", entry, actualPrice, entryDifferent},
		{"최초 손절가", p.InitialStop, e.InitialStop, !decimalEqual(p.InitialStop, e.InitialStop)},
		{"목표가", journalTargetsText(p.Targets), journalTargetsText(e.Targets), !slices.EqualFunc(p.Targets, e.Targets, decimalEqual)},
		{"청산 분할", journalTPText(p.TPLevels), journalTPText(e.TPLevels), !slices.EqualFunc(p.TPLevels, e.TPLevels, levelsEqual)},
		{"수량·위험 비율", quantity, e.Quantity, quantityDifferent},
		{"R", p.PlannedR, actualRText, rDifferent},
	}
}
