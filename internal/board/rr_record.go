package board

import (
	"context"
	"math/big"
	"net/http"
	"sort"
	"strings"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/positionsim"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/riskreward"
)

type rrRecordStore interface {
	ListOwnedPractice(context.Context, string) ([]predictions.PracticeRow, int, error)
	GetRRRecordPreference(context.Context, string) (predictions.RRRecordPreference, error)
	SaveRRRecordPreference(context.Context, string, predictions.RRRecordPreference) error
}

type rrPositionRecordSource interface {
	ListPositionsByActor(context.Context, string) ([]predictions.PositionEventRow, error)
}

type rrRecordItem struct {
	Source, Setup, Market, TF, Symbol, Side, Outcome                                      string
	Entry, Stop, Target, Planned, NetPlanned, BreakEven, NetBreakEven, Realised, Quantity string
	CriterionURL                                                                          string
	exactRealised                                                                         *big.Rat
}

type rrRecordGroup struct {
	Label                                        string
	Stats                                        riskreward.Summary
	WinRate, AverageWin, AverageLoss, Expectancy string
}

type rrSummarySection struct {
	Label  string
	Groups []rrRecordGroup
}

type rrRecordPage struct {
	Records                 []rrRecordItem
	BySetup, ByMarket, ByTF []rrRecordGroup
	Summaries               []rrSummarySection
	Preference              predictions.RRRecordPreference
	LegacyCount             int
	Message, Error          string
}

func (s server) rrRecords(w http.ResponseWriter, r *http.Request) {
	identity, ok := auth.IdentityFrom(r.Context())
	if !ok || strings.TrimSpace(identity.Email) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	owner := auth.PrincipalKey(identity.Email)
	source, ok := s.practice.(rrRecordStore)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	page := rrRecordPage{Preference: predictions.RRRecordPreference{RiskPercent: "1"}}
	if r.Method == http.MethodPost {
		if !sameOrigin(r) {
			http.NotFound(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxPositionForm)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
			return
		}
		prefs := predictions.RRRecordPreference{RiskPercent: form(r, "risk_percent"), AccountValue: form(r, "account_value")}
		if !riskreward.ValidPercent(prefs.RiskPercent) || (prefs.AccountValue != "" && !positiveExact(prefs.AccountValue)) {
			page.Error = "계좌 금액은 비우거나 0보다 큰 소수로, 위험 비율은 0% 초과 100% 이하로 입력하세요."
		} else if err := source.SaveRRRecordPreference(r.Context(), owner, prefs); err != nil {
			page.Error = "설정을 저장하지 못했습니다."
		} else {
			page.Preference = prefs
			page.Message = "설정을 저장했습니다."
		}
	}
	if stored, err := source.GetRRRecordPreference(r.Context(), owner); err == nil {
		if page.Message == "" && page.Error == "" || page.Preference.RiskPercent == "1" && page.Preference.AccountValue == "" {
			page.Preference = stored
		}
	} else if page.Error == "" {
		page.Error = "설정을 불러오지 못했습니다."
	}
	practice, legacy, err := source.ListOwnedPractice(r.Context(), owner)
	if err != nil {
		page.Error = "연습 기록을 불러오지 못했습니다."
	} else {
		page.LegacyCount = legacy
		for _, row := range practice {
			page.addPractice(s, r, row)
		}
	}
	if s.positions != nil {
		var rows []predictions.PositionEventRow
		var err error
		if all, ok := s.positions.src.(rrPositionRecordSource); ok {
			rows, err = all.ListPositionsByActor(r.Context(), owner)
		} else {
			rows, err = s.positions.src.ListPositions(r.Context(), predictions.PositionFilter{Actor: owner, Limit: predictions.MaxPositions})
		}
		if err == nil {
			for _, group := range groupPositions(rows) {
				res := s.positions.replay(r.Context(), group, nowFunc())
				page.addPosition(res, group, page.Preference)
			}
		} else if page.Error == "" {
			page.Error = "가상 포지션을 불러오지 못했습니다."
		}
	}
	page.summarize()
	s.render(w, r, "rr-records", page, http.StatusOK)
}

func positiveExact(value string) bool {
	r, ok := riskreward.PositiveDecimal(value)
	return ok && r.Sign() > 0
}

func (p *rrRecordPage) addPractice(s server, r *http.Request, row predictions.PracticeRow) {
	entry, stop, target, side := row.RREntry, row.RRStop, row.RRTarget, row.RRSide
	item := rrRecordItem{Source: "연습", Setup: rrSetupLabel(row.Kind), Market: row.Market, TF: row.TF,
		Symbol: row.Symbol, Side: rrSideLabel(side), Entry: entry, Stop: stop, Target: target}
	if s.criteria != nil {
		item.CriterionURL = practiceCriterionURL(row.Kind, row.Market, row.Symbol, row.TF)
	}
	planned, net, grossBE, netBE, ok := plannedMetrics(row.Market, side, entry, stop, target)
	if ok {
		item.Planned, item.NetPlanned = rrText(planned), rrText(net)
		item.BreakEven, item.NetBreakEven = rrPercent(grossBE), rrPercent(netBE)
		item.Quantity = rrSizeQuantity(row.Market, side, entry, stop, target, p.Preference)
	}
	if row.Double != nil {
		item.Outcome, item.exactRealised = rrDoublePracticeOutcome(s, r, row)
		if item.exactRealised != nil {
			item.Realised = rrText(item.exactRealised)
		}
	} else {
		status, exit := rrPracticeOutcome(s, r, row)
		item.Outcome = status
		if status == "목표" || status == "손절" {
			if realised, reason := riskreward.RealisedR(entry, stop, exit, side); reason == "" {
				item.Realised = rrText(realised)
				item.exactRealised = realised
			}
		}
	}
	p.Records = append(p.Records, item)
}

func rrDoublePracticeOutcome(s server, r *http.Request, row predictions.PracticeRow) (string, *big.Rat) {
	neck, levels, ok := practiceDoubleLevels(*row.Double, row.Direction == "bear")
	if !ok || !s.chartAvailable(row.Market) {
		return "자료 부족", nil
	}
	now := nowFunc()
	bars := s.practiceHistory(r.Context(), row, now)
	results, event := observePracticeDouble(row, bars, now, false, neck, levels)
	trade := results.Break
	if row.Double.EntryStyle == doubleRetestLimit {
		trade = results.Retest
	}
	key := event.Key
	if trade.Exit.Key != "" {
		key = trade.Exit.Key
	} else if trade.Fill.Key == "retest_unfilled" || trade.Fill.Key == "break_unfilled" {
		key = trade.Fill.Key
	}
	realised, _ := new(big.Rat).SetString(trade.exactR)
	return practiceLabels[key], realised
}

func rrPracticeOutcome(s server, r *http.Request, row predictions.PracticeRow) (string, string) {
	if s.chart == nil && s.binance == nil {
		return "자료 부족", ""
	}
	var bars []chartBar
	func() {
		defer func() { _ = recover() }()
		bars = s.practiceHistory(r.Context(), row, nowFunc())
	}()
	if _, _, ok := plannedRatios(row.Market, row.RRSide, row.RREntry, row.RRStop, row.RRTarget); !ok {
		return "계획값 오류", ""
	}
	if row.Kind == "cup_handle" || row.Kind == predictions.PracticeDiamond {
		out := observePractice(row, bars, nowFunc(), false)
		if out.Result.Key == "unavailable" {
			return "자료 부족", ""
		}
		if out.Result.Key == "invalid_risk" {
			return "평가 불가", ""
		}
		if out.Result.Key == "unresolved" {
			return "순서 불명", ""
		}
		if out.Result.Key == "pending" || out.Result.Key == "break_unfilled" {
			return "진행 중", ""
		}
		if row.Kind == "cup_handle" && out.Cup != nil {
			half := out.Cup.Break
			if half.Fill.Key != "filled" {
				half = out.Cup.Retest
			}
			if half.Exit.Key == "stopped" {
				return "손절", half.ExitPrice
			}
			if half.Exit.Key == "min_target" || half.Exit.Key == "max_target" {
				return "목표", half.ExitPrice
			}
			return "진행 중", ""
		}
		if row.Kind == predictions.PracticeDiamond && out.Diamond != nil && out.Diamond.Entry.Key != "" {
			return rrDiamondOutcome(row, out.Diamond.Variants)
		}
		return "진행 중", ""
	}
	start, count, event := practiceWindow(row, bars, nowFunc(), false)
	if event.Key == "unavailable" {
		return "자료 부족", ""
	}
	if event.Key == "pending" {
		return "진행 중", ""
	}
	stop, _ := riskreward.PositiveDecimal(row.RRStop)
	target, _ := riskreward.PositiveDecimal(row.RRTarget)
	for i := start + 1; i <= start+count; i++ {
		bar := bars[i]
		if !practiceConsecutive(row, bars[i-1], bar) || !bar.Known || bar.Partial {
			return "자료 부족", ""
		}
		high, hOK := riskreward.PositiveDecimal(bar.HighS)
		low, lOK := riskreward.PositiveDecimal(bar.LowS)
		if !hOK || !lOK {
			return "자료 부족", ""
		}
		stopHit, targetHit := high.Cmp(stop) >= 0 && row.RRSide == "short", low.Cmp(target) <= 0 && row.RRSide == "short"
		if row.RRSide == "long" {
			stopHit, targetHit = low.Cmp(stop) <= 0, high.Cmp(target) >= 0
		}
		switch {
		case stopHit && targetHit:
			return "순서 불명", ""
		case stopHit:
			return "손절", row.RRStop
		case targetHit:
			return "목표", row.RRTarget
		}
	}
	if count < row.Deadline && practiceDeadlineClosed(row, bars[start], nowFunc()) {
		return "자료 부족", ""
	}
	return "진행 중", ""
}

// rrDiamondOutcome decides the record from the variants' exits. A variant that
// only ran out of time decides nothing.
func rrDiamondOutcome(row predictions.PracticeRow, variants [2]practiceDiamondVariant) (string, string) {
	var exits []string
	for _, variant := range variants {
		if !variant.InvalidRisk && variant.Exit.Key != "" && variant.Exit.Key != "deadline_exit" {
			exits = append(exits, variant.Exit.Key)
		}
	}
	for _, key := range exits {
		if key == "unresolved" {
			return "순서 불명", ""
		}
	}
	if len(exits) == 2 && exits[0] != exits[1] {
		return "순서 불명", ""
	}
	for _, key := range exits {
		if key == "stopped" {
			return "손절", row.RRStop
		}
	}
	for _, key := range exits {
		if key == "target_first" {
			return "목표", row.RRTarget
		}
	}
	return "진행 중", ""
}

func (p *rrRecordPage) addPosition(res positionsim.Result, events []predictions.PositionEventRow, pref predictions.RRRecordPreference) {
	if res.Status != positionsim.StatusStopped && res.Status != positionsim.StatusClosed || res.Realised.R == "" {
		return
	}
	open := events[0]
	item := rrRecordItem{Source: "가상 포지션", Setup: "수동", Market: open.ChartMarket, TF: open.TF,
		Symbol: open.Symbol, Side: rrSideLabel(open.Side), Entry: res.AvgEntry, Stop: res.InitialStop, Outcome: statusText[res.Status]}
	if realised, ok := new(big.Rat).SetString(res.Realised.R); ok {
		item.Realised = rrText(realised)
	}
	if realised, ok := new(big.Rat).SetString(res.ExactRealisedR); ok {
		item.exactRealised = realised
	}
	for _, ev := range events {
		if ev.Type == predictions.EventTargetSet {
			item.Target = ev.Price
			break
		}
	}
	if planned, net, grossBE, netBE, ok := plannedMetrics(item.Market, open.Side, item.Entry, item.Stop, item.Target); ok {
		item.Planned, item.NetPlanned = rrText(planned), rrText(net)
		item.BreakEven, item.NetBreakEven = rrPercent(grossBE), rrPercent(netBE)
		item.Quantity = rrSizeQuantity(item.Market, open.Side, item.Entry, item.Stop, item.Target, pref)
	}
	p.Records = append(p.Records, item)
}

func rrSizeQuantity(market, side, entry, stop, target string, pref predictions.RRRecordPreference) string {
	if pref.AccountValue == "" {
		return ""
	}
	in := riskreward.Input{Market: market, Side: side, Entry: entry, Stop: stop,
		Targets: []string{target}, Account: pref.AccountValue, RiskPercent: pref.RiskPercent}
	out, reason := riskreward.Calculate(in)
	if reason != "" || out.Quantity == nil {
		return ""
	}
	return rrText(out.Quantity)
}

func plannedRatios(market, side, entry, stop, target string) (*big.Rat, *big.Rat, bool) {
	planned, net, _, _, ok := plannedMetrics(market, side, entry, stop, target)
	return planned, net, ok
}

func plannedMetrics(market, side, entry, stop, target string) (planned, net, grossBE, netBE *big.Rat, ok bool) {
	out, reason := riskreward.Calculate(riskreward.Input{Market: market, Side: side, Entry: entry, Stop: stop, Targets: []string{target}})
	if reason != "" || len(out.Targets) != 1 {
		return nil, nil, nil, nil, false
	}
	item := out.Targets[0]
	return item.Ratio, item.NetRatio, item.BreakEven,
		new(big.Rat).Inv(new(big.Rat).Add(big.NewRat(1, 1), item.NetRatio)), true
}

func rrSetupLabel(kind string) string {
	switch kind {
	case "cup_handle":
		return "컵앤핸들"
	case "diamond":
		return "다이아몬드"
	case "double_bottom", "double_top":
		return practiceLabels[kind]
	case "order_block":
		return "오더블록"
	case "fvg":
		return "FVG"
	default:
		return "수동"
	}
}

func rrSideLabel(side string) string {
	if side == "short" {
		return "숏"
	}
	if side == "long" {
		return "롱"
	}
	return ""
}

func (p *rrRecordPage) summarize() {
	values := map[string]map[string][]*big.Rat{
		"setup": {}, "market": {}, "tf": {},
	}
	for _, item := range p.Records {
		if item.Realised == "" {
			continue
		}
		r := item.exactRealised
		if r == nil {
			var ok bool
			r, ok = new(big.Rat).SetString(item.Realised)
			if !ok {
				continue
			}
		}
		for dimension, label := range map[string]string{"setup": item.Setup, "market": item.Market, "tf": item.TF} {
			if values[dimension][label] == nil {
				values[dimension][label] = []*big.Rat{}
			}
			values[dimension][label] = append(values[dimension][label], r)
		}
	}
	makeGroups := func(dimension string) []rrRecordGroup {
		labels := make([]string, 0, len(values[dimension]))
		for label := range values[dimension] {
			labels = append(labels, label)
		}
		sort.Strings(labels)
		out := make([]rrRecordGroup, 0, len(labels))
		for _, label := range labels {
			stats, ok := riskreward.Summarize(values[dimension][label])
			if !ok {
				continue
			}
			group := rrRecordGroup{Label: label, Stats: stats, WinRate: rrPercent(stats.WinRate),
				AverageWin: rrOptional(stats.AverageWin), AverageLoss: rrOptional(stats.AverageLoss), Expectancy: rrText(stats.Expectancy)}
			out = append(out, group)
		}
		return out
	}
	p.BySetup, p.ByMarket, p.ByTF = makeGroups("setup"), makeGroups("market"), makeGroups("tf")
	p.Summaries = []rrSummarySection{{"설정 종류", p.BySetup}, {"시장", p.ByMarket}, {"시간봉", p.ByTF}}
}

func rrText(value *big.Rat) string {
	if value == nil {
		return ""
	}
	digits, exact := value.FloatPrec()
	if !exact {
		digits = 6
	}
	text := value.FloatString(digits)
	if strings.Contains(text, ".") {
		text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	}
	return text
}

func rrOptional(value *big.Rat) string {
	if value == nil {
		return "—"
	}
	return rrText(value)
}

func rrPercent(value *big.Rat) string {
	if value == nil {
		return "—"
	}
	return rrText(new(big.Rat).Mul(value, big.NewRat(100, 1))) + "%"
}
