package board

import (
	"sort"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type dataUseItem struct {
	Name     string
	StoredAt string
	Cutoff   string
	Applied  string
	Reason   string
}

type dataInput struct {
	name, key, factor string
	source            string
}

var dataInputs = []dataInput{
	{name: "토스 투자자 순위", key: "toss_investor_rankings"},
	{name: "장중 수급", key: "toss_investor_rankings", factor: "intraday_investor_flow"},
	{name: "섹터 강도", key: "sector_strength", factor: "sector_strength"},
	{name: "토스 AI", key: "event_direction", factor: "event_direction", source: "toss_ai"},
	{name: "event_direction", factor: "event_direction"},
	{name: "rsi_5m", key: "rsi_5m", factor: "rsi_5m"},
}

func buildDataUse(run autotrader.ScoringRun, row autotrader.ScoringRow, stored map[string]time.Time) []dataUseItem {
	items := make([]dataUseItem, 0, len(dataInputs)+len(run.FactorValidation))
	eventSource := resolvedEventSource(run, row)
	for _, input := range dataInputs {
		validation, hasValidation := run.FactorValidation[input.factor]
		provisional, hasProvisional := row.ProvisionalFactors[input.factor]
		item := dataUseItem{Name: input.name, StoredAt: storedTime(stored, input.key), Cutoff: "미확인", Applied: "미확인"}
		if input.factor == "event_direction" {
			if eventSource != "" && input.source == "" {
				item.Name += " · 출처 " + eventSource
			}
			if input.source == "" && (input.key == "" || eventSource != "" && eventSource != "toss_ai") {
				item.StoredAt = "확인 불가"
			}
		}
		if input.source != "" {
			if eventSource == input.source {
				if hasProvisional {
					switch provisional.State {
					case "used":
						item.Cutoff, item.Applied = "가능", "반영"
					case "unused":
						item.Cutoff, item.Applied = cutoffFromUnusedReason(provisional.Reason), "미반영"
						item.Reason = provisional.Reason
					}
				} else if hasValidation {
					item.Cutoff = cutoffFromValidation(validation, run.CutoffAt, run.Market)
				}
			} else if eventSource != "" {
				item.Cutoff, item.Applied = "해당 없음", "미반영"
			}
		} else if input.factor == "" {
			item.Cutoff = "회차 기록 없음"
			item.Applied = "점수 요인 아님"
		} else if hasProvisional {
			switch provisional.State {
			case "used":
				item.Cutoff, item.Applied = "가능", "반영"
			case "unused":
				item.Cutoff, item.Applied = cutoffFromUnusedReason(provisional.Reason), "미반영"
				item.Reason = provisional.Reason
			default:
				item.Reason = "provisional_state_unrecorded"
			}
		} else if hasValidation {
			item.Cutoff = cutoffFromValidation(validation, run.CutoffAt, run.Market)
			if validation.SourceReason != "" {
				item.Reason = validation.SourceReason
			}
			if validation.SourceState == "not_applicable" {
				item.Applied = "해당 없음"
			} else {
				item.Applied = "미확인"
			}
		}
		items = append(items, item)
	}

	validated := make(map[string]bool, len(run.FactorValidation))
	for name := range run.FactorValidation {
		if run.FactorValidation[name].ValidationState == "validated" {
			validated[name] = true
		}
	}
	for name, factor := range row.Factors {
		if factor.ValidationState == "validated" {
			validated[name] = true
		}
	}
	keys := make([]string, 0, len(validated))
	for name := range validated {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	for _, name := range keys {
		validation := run.FactorValidation[name]
		factor, hasFactor := row.Factors[name]
		item := dataUseItem{Name: "검증된 요인 · " + label(name), StoredAt: storedTime(stored, "validated_factors"), Cutoff: cutoffFromValidation(validation, run.CutoffAt, run.Market), Applied: "미확인"}
		if hasFactor && recordedUsage(factor) {
			if factor.Usage == "used" {
				item.Cutoff, item.Applied = "가능", "반영"
			} else {
				item.Applied = "미반영"
				item.Reason = factor.Reason
				if item.Reason == "" {
					item.Reason = factor.UsageReason
				}
			}
		} else if hasFactor && factor.UsageReason != "" {
			item.Reason = factor.UsageReason
		}
		if item.Reason == "" && validation.SourceReason != "" {
			item.Reason = validation.SourceReason
		}
		items = append(items, item)
	}
	return items
}

func resolvedEventSource(run autotrader.ScoringRun, row autotrader.ScoringRow) string {
	if factor, ok := row.ProvisionalFactors["event_direction"]; ok && factor.Source != "" {
		return factor.Source
	}
	if validation, ok := run.FactorValidation["event_direction"]; ok && validation.Source != "" {
		return validation.Source
	}
	if factor, ok := row.Factors["event_direction"]; ok && factor.Observation != nil {
		return factor.Observation.Source
	}
	return ""
}

func storedTime(stored map[string]time.Time, key string) string {
	if at, ok := stored[key]; ok && !at.IsZero() {
		return date(at)
	}
	return "확인 불가"
}

func cutoffFromUnusedReason(reason string) string {
	switch reason {
	case "time_unproven", "not_collected":
		return "불가"
	case "stale":
		return "가능 · 오래됨"
	case "not_applicable":
		return "해당 없음"
	default:
		return "미확인"
	}
}

func cutoffFromValidation(validation autotrader.FactorValidation, cutoff time.Time, market string) string {
	switch validation.SourceState {
	case "wired":
		if validation.FirstStoredSession != nil && *validation.FirstStoredSession != "" {
			cutoffSession := cutoff.In(kst).Format("2006-01-02")
			if market == "us" {
				cutoffSession = cutoff.UTC().Format("2006-01-02")
			}
			if *validation.FirstStoredSession > cutoffSession {
				return "불가"
			}
			return "가능 · 최초 적재 " + *validation.FirstStoredSession
		}
		if validation.FirstStoredSessionReason == "no_stored_session" || validation.FirstStoredSessionReason == "source_not_collected" {
			return "불가"
		}
		return "미확인"
	case "not_applicable":
		return "해당 없음"
	case "not_collected", "unavailable":
		return "불가"
	case "not_tracked":
		return "미확인"
	default:
		return "미확인"
	}
}
