package board

import (
	"strings"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const (
	noUpbitQuote     = "업비트 최신 시세 조회 없음: 보드는 국내·미국 시세만 읽습니다(AT 업비트 시세의 거래소 시각·수신 시각 필드 필요)"
	noUpbitOrderbook = "업비트 호가 조회 없음: 보드가 호가 자료를 읽지 않습니다(AT 호가 스냅샷의 거래소 시각·수신 시각 필드 필요)"
)

// coinEvidence builds the crypto detail's evidence lines: quote and order-book
// times, the support basis, each stage's amount, trigger, invalidation and
// expiry, and the next re-evaluation. A value the board cannot read says
// "미확인" with the reason; it is never left blank (hk 8589).
func (s server) coinEvidence(current *symbolRun, own *autotrader.DerivedLevelPlan, selected planView) []firstLine {
	line := func(id, name, text string) firstLine {
		return firstLine{ID: id, Name: name, State: lineMissing, Text: text, Source: "AT 점수 회차", At: "시각 없음"}
	}
	lines := []firstLine{
		line("first-coin-quote", "시세 시각", "거래소 시각 미확인 · 우리 수신 시각 미확인 · "+noUpbitQuote),
		line("first-coin-orderbook", "호가 시각", "거래소 시각 미확인 · 우리 수신 시각 미확인 · "+noUpbitOrderbook),
	}
	lines[0].Source, lines[1].Source = "시세 출처 없음", "호가 출처 없음"
	if current == nil {
		lines = append(lines, line("first-coin-support", "지지 근거", "미확인 · 저장된 회차 없음"),
			line("first-coin-stages", "단계", "미확인 · 저장된 회차 없음"),
			line("first-coin-next", "다음 재평가", "미확인 · 저장된 회차 없음"))
		return lines
	}
	support := line("first-coin-support", "지지 근거", supportText(own, current))
	support.Source, support.At = runSource(current), runCutoff(current)
	if own != nil {
		support.State = lineValue
	}
	lines = append(lines, support)
	for _, stage := range stageLines(current, selected) {
		lines = append(lines, stage)
	}
	next := line("first-coin-next", "다음 재평가", nextEvaluationText(own))
	next.Source, next.At = runSource(current), runCutoff(current)
	if own != nil {
		next.State = lineValue
	}
	return append(lines, next)
}

func known(value, reason string) string {
	if value == "" {
		return "미확인(" + reason + ")"
	}
	return value
}

func optionalText(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// supportText names the confirmed bar the plan was cut at and the support
// level, ATR and resistance it took from that bar.
func supportText(plan *autotrader.DerivedLevelPlan, current *symbolRun) string {
	if plan == nil {
		return "미확인 · 이 행의 " + planAsOf(current, current.run.CutoffAt, planEvidence{}).Absent
	}
	price := func(value *string) string { return planPriceText(plan.QuoteCurrency, "upbit", value) }
	bar := optionalText(plan.LastBarAt)
	if at, ok := parsePlanTime(plan.LastBarAt); ok {
		bar = date(at)
	}
	cutoff := plan.DataCutoff
	if at, ok := parsePlanTime(&plan.DataCutoff); ok {
		cutoff = date(at)
	}
	return joinText(
		"마지막 확정 봉 "+known(bar, "계획이 마지막 봉 시각을 주지 않음"),
		"자료 기준 "+known(cutoff, "계획이 자료 기준 시각을 주지 않음"),
		"지지 "+known(price(plan.SupportPrice), "계획이 지지가를 주지 않음"),
		"저항 "+known(price(plan.ResistancePrice), "계획이 저항가를 주지 않음"),
		"ATR "+known(optionalText(plan.Atr), "계획이 ATR을 주지 않음"),
		"봉 개수·시간대 미확인(계획이 봉 목록을 주지 않음)",
	)
}

// stageLines is one line per row of the symbol in the current run: the new
// entry, the add-on and the reduce stage, each by its own plan only.
func stageLines(current *symbolRun, selected planView) []firstLine {
	var lines []firstLine
	for _, name := range boards {
		if !applies(current.run, name) {
			continue
		}
		for _, row := range current.run.Boards[name] {
			if row.Symbol != current.row.Symbol {
				continue
			}
			hit := &symbolRun{run: current.run, board: name, row: row}
			view := planAsOf(hit, current.run.CutoffAt, planEvidence{})
			if name == current.board && effectiveRowKind(row.RowKind) == effectiveRowKind(current.row.RowKind) {
				view = selected
			}
			title := label(name)
			if name == "buy" {
				title = rowKindLabel(row.RowKind)
			}
			l := firstLine{ID: "first-coin-stage-" + name + "-" + strings.ReplaceAll(effectiveRowKind(row.RowKind), "_", "-"), Name: title + " 단계", State: lineMissing,
				Source: runSource(hit), At: runCutoff(hit)}
			if !view.Present {
				l.Text = view.Absent + " · 금액·발동 조건·무효화·만료 모두 미확인(이 행에 연결된 계획 없음)"
			} else {
				l.State = lineValue
				trigger := joinText(view.Trigger, labelled("익절 ", view.TakeProfit), labelled("손절 ", view.StopLeg))
				l.Text = joinText(
					view.Status,
					"금액 "+known(view.Quantity, "계획이 수량·금액을 주지 않음"),
					"발동 "+known(trigger, "계획이 발동 조건을 주지 않음"),
					"무효화 "+known(invalidationText(view), "계획이 손절·무효화가를 주지 않음"),
					"만료 "+known(strings.TrimPrefix(view.Expiry, "만료 "), "계획이 만료 시각을 주지 않음"),
				)
			}
			lines = append(lines, l)
		}
	}
	return lines
}

func invalidationText(v planView) string {
	if v.StopInvalidation != "" {
		return v.StopInvalidation
	}
	return v.StopLeg
}

// nextEvaluationText says when the plan is next re-evaluated from what the
// plan itself records. AT gives no scoring-run schedule, so that part is
// always unknown.
func nextEvaluationText(plan *autotrader.DerivedLevelPlan) string {
	const run = "다음 점수 회차 미확인(AT가 회차 일정을 주지 않음)"
	if plan == nil {
		return run + " · 계획 갱신 시각 미확인(이 행에 연결된 계획 없음)"
	}
	refresh := "계획 갱신 시각 미확인(계획이 만료 시각을 주지 않음)"
	if expiry, ok := parsePlanTime(plan.ValidUntil); ok {
		refresh = "계획 만료 " + date(expiry) + "까지 유효, 이후 갱신 필요"
	}
	if plan.LongHorizon != nil && plan.LongHorizon.NextReviewDate != "" {
		refresh += " · 장기 검토 " + plan.LongHorizon.NextReviewDate
	}
	return run + " · " + refresh
}
