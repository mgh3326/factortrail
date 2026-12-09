package board

import (
	"context"
	"slices"
	"strconv"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// planEvidenceFor reads what the strategy source says about one plan: whether
// an E1 intent or a child request names its id and version, whether a fill
// does, and whether the strategy that trades the market is registered live and
// running. Only the symbol detail calls it: the list never reads it. Nothing
// is written, and a source that cannot be read leaves the stage at the closest
// earlier one with the reason (hk 8589).
func (s server) planEvidenceFor(ctx context.Context, market string, plan *autotrader.DerivedLevelPlan) planEvidence {
	if plan == nil || plan.PlanID == nil {
		return planEvidence{OrdersReason: "계획 번호 없음"}
	}
	if s.strategies == nil {
		return planEvidence{OrdersReason: "전략 활동 조회 연결 없음", StrategyReason: "전략 활동 조회 연결 없음"}
	}
	list, err := s.strategies.List(ctx)
	if err != nil {
		return planEvidence{OrdersReason: "전략 목록 조회 실패", StrategyReason: "전략 목록 조회 실패"}
	}
	id, version := strconv.FormatInt(*plan.PlanID, 10), strconv.Itoa(plan.PlanVersion)
	ev := planEvidence{OrdersRead: true, StrategyRead: true}
	matched := 0
	for _, st := range list {
		if !slices.Contains(st.Markets, market) {
			continue
		}
		matched++
		activity, err := s.strategies.Activity(ctx, st.StrategyID)
		if err != nil {
			ev.OrdersRead, ev.StrategyRead = false, false
			ev.OrdersReason, ev.StrategyReason = "전략 활동 조회 실패", "전략 활동 조회 실패"
			continue
		}
		if st.Stage == "live" {
			ev.Approved = true
		}
		if activity.Status == "live_running" {
			ev.Running = true
		}
		if sourceNotice(activity.Sources, "execution_children", "AT가 E1 주문 요청을 아직 제공하지 않습니다.") != "" {
			ev.OrdersRead = false
			ev.OrdersReason = sourceNotice(activity.Sources, "execution_children", "AT가 E1 주문 요청을 아직 제공하지 않습니다.")
		}
		names := func(row autotrader.StrategyActivityRow) bool {
			return activityValueFrom(row, "level_plan_id") == id && activityValueFrom(row, "plan_version") == version
		}
		for _, row := range activity.ExecutionChildren {
			if !names(row) {
				continue
			}
			ev.Intent = true
			if activityValueFrom(row, "action") != "" && activityValueFrom(row, "state") == "accepted" {
				ev.Submitted = true
			}
		}
		for _, row := range activity.Fills {
			if names(row) {
				ev.Filled = true
			}
		}
	}
	if matched == 0 {
		return planEvidence{OrdersReason: "이 시장을 다루는 전략 없음", StrategyReason: "이 시장을 다루는 전략 없음"}
	}
	return ev
}
