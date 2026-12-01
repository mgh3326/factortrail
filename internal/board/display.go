package board

import (
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

var (
	markets     = []string{"kr", "us", "upbit", "binance"}
	boards      = []string{"buy", "sell", "cash_raising", "futures_close", "futures_short"}
	kst         = time.FixedZone("KST", 9*60*60)
	boardLabels = map[string]string{
		"buy": "매수 후보", "sell": "매도 검토", "cash_raising": "현금 확보",
		"futures_close": "선물 포지션 청산", "futures_short": "선물 숏 후보",
	}
	labels = map[string]string{
		"kr": "국내", "us": "미국", "upbit": "업비트", "binance": "바이낸스",
		"regular": "정규장", "pre_regular": "정규장 전", "post_regular": "정규장 후",
		"continuous": "상시 거래", "closed": "장 종료",
		"momentum": "모멘텀", "flow": "수급", "investor_flow": "투자자 수급", "news": "뉴스",
		"distance_to_support": "지지선 거리", "rsi": "RSI", "volatility": "변동성", "turnover": "거래대금",
		"consensus_revision": "컨센서스 변화", "disclosure_direction": "공시 방향",
		"news_direction": "뉴스 방향", "earnings_distance": "실적 발표까지 남은 기간",
		"used": "사용됨", "present_but_stale": "오래된 값 있음", "missing": "데이터 누락",
		"active": "유효", "watch": "관찰",
		"no_positions": "보유 없음", "position_snapshot_unavailable": "포지션 스냅숏 미수신",
		"no_ranked_candidates":          "순위가 매겨진 후보 없음",
		"no_candidate_source_rows":      "후보 원천 데이터 없음",
		"no_stored_usdm_daily_bars":     "저장된 USD-M 일봉 없음",
		"no_sell_candidates":            "매도 검토 후보 없음",
		"no_cash_raising_candidates":    "현금 확보 후보 없음",
		"no_futures_short_candidates":   "선물 숏 후보 없음",
		"no_futures_close_candidates":   "선물 청산 후보 없음",
		"holdings_coverage_unknown":     "보유 데이터 범위 미확인",
		"holdings_snapshot_unavailable": "보유 스냅숏 미수신",
		"holdings_snapshot_age_unknown": "보유 스냅숏 시각 미확인",
		"holdings_snapshot_stale":       "오래된 보유 스냅숏",
		"snapshot_unavailable":          "스냅숏을 불러올 수 없음",
		"not_recorded":                  "기록 없음", "no_used_price_factors": "사용된 가격 요인 없음",
		"market_risk": "시장 위험", "missing_data": "데이터 누락",
		"insufficient_coverage": "비교 표본 부족", "below_minimum_readiness": "최소 준비율 미달",
		"no_comparable_factors": "비교 가능한 요인 없음", "readiness_unknown": "준비율 미확인",
		"excluded": "순위 제외", "stale": "오래된 데이터", "missing_bars": "가격 봉 누락",
	}
)

func label(key string) string {
	if factor, ok := strings.CutPrefix(key, "required_factor_missing:"); ok {
		return "필수 요인 누락 · " + label(factor)
	}
	if text := boardLabels[key]; text != "" {
		return text
	}
	if text := labels[key]; text != "" {
		return text
	}
	return strings.ReplaceAll(key, "_", " ")
}

func stateLabel(state string) string {
	switch state {
	case "ranked":
		return "후보 있음"
	case "held":
		return "보류"
	case "empty":
		return "후보 없음"
	case "unavailable":
		return "사용 불가"
	case "not_applicable":
		return "해당 없음"
	default:
		return "상태 미확인"
	}
}

func sessionHeading(session string) string {
	switch session {
	case "pre_regular":
		return "장 시작 전"
	case "regular":
		return "정규장"
	case "post_regular":
		return "장 마감 후"
	case "continuous":
		return "상시 거래"
	case "closed":
		return "장 종료"
	default:
		return label(session)
	}
}

func date(t time.Time) string {
	return t.In(kst).Format("2006-01-02 15:04 KST")
}

func priceBasis(run *autotrader.ScoringRun) string {
	if run.PriceBasisAt != nil {
		return "가격 기준 " + date(*run.PriceBasisAt)
	}
	if run.PriceBasisReason != "" {
		return "가격 기준 미제공 (" + label(run.PriceBasisReason) + ")"
	}
	return "가격 기준 미제공"
}

func age(t time.Time) string {
	elapsed := time.Since(t)
	switch {
	case elapsed < time.Minute:
		return "1분 미만 전"
	case elapsed < time.Hour:
		return fmt.Sprintf("%d분 전", elapsed/time.Minute)
	case elapsed < 24*time.Hour:
		return fmt.Sprintf("%d시간 전", elapsed/time.Hour)
	default:
		return fmt.Sprintf("%d일 전", elapsed/(24*time.Hour))
	}
}

func unknown(value string) string {
	if value == "" {
		return "미확인"
	}
	return value
}

func present(value *string) string {
	if value == nil || *value == "" {
		return "미제공"
	}
	return *value
}

func planReason(reason string) string {
	switch reason {
	case "no_plan_proven_at_cutoff":
		return "기준 시점에 확인된 계획 없음"
	case "plan_product_unsupported":
		return "이 상품은 계획을 지원하지 않음"
	case "source_unavailable":
		return "계획 정보를 불러올 수 없음"
	default:
		return label(reason)
	}
}

func rowReason(row autotrader.ScoringRow) string {
	if row.ScoreReason != "" {
		return row.ScoreReason
	}
	return row.ReduceReason
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func coverage(row autotrader.ScoringRow) string {
	if len(row.Factors) == 0 {
		return "미확인"
	}
	used := 0
	for _, factor := range row.Factors {
		if factor.Usage == "used" {
			used++
		}
	}
	return fmt.Sprintf("%d/%d", used, len(row.Factors))
}

type factorView struct {
	Name string
	autotrader.ScoringFactor
	Contribution string
}

type factorGroup struct {
	Title   string
	Factors []factorView
}

func factorGroups(factors map[string]autotrader.ScoringFactor) []factorGroup {
	groups := []factorGroup{
		{Title: "긍정 기여 · 사용 요인"},
		{Title: "부정 기여 · 사용 요인"},
		{Title: "기여도 미확인 · 사용 요인"},
		{Title: "오래된 값 있음"},
		{Title: "데이터 누락"},
		{Title: "사용 상태 미확인"},
	}
	keys := make([]string, 0, len(factors))
	for name := range factors {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	for _, name := range keys {
		factor := factors[name]
		view := factorView{Name: name, ScoringFactor: factor}
		switch factor.Usage {
		case "used":
			if score, ok := new(big.Rat).SetString(factor.Percentile); ok {
				switch score.Sign() {
				case 1:
					view.Contribution = "긍정"
					groups[0].Factors = append(groups[0].Factors, view)
				case -1:
					view.Contribution = "부정"
					groups[1].Factors = append(groups[1].Factors, view)
				default:
					view.Contribution = "중립"
					groups[2].Factors = append(groups[2].Factors, view)
				}
			} else {
				view.Contribution = "미확인"
				groups[2].Factors = append(groups[2].Factors, view)
			}
		case "present_but_stale":
			groups[3].Factors = append(groups[3].Factors, view)
		case "missing":
			groups[4].Factors = append(groups[4].Factors, view)
		default:
			groups[5].Factors = append(groups[5].Factors, view)
		}
	}
	var populated []factorGroup
	for _, group := range groups {
		if len(group.Factors) != 0 {
			populated = append(populated, group)
		}
	}
	return populated
}

func scaled(value string, places int, suffix string) string {
	if !strings.Contains(value, "/") {
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n*100, 0) {
			return "미확인"
		}
		return fmt.Sprintf("%.*f%s", places, n*100, suffix)
	}
	if len(value) > 128 {
		return "미확인"
	}
	n, ok := new(big.Rat).SetString(value)
	if !ok {
		return "미확인"
	}
	return n.Mul(n, big.NewRat(100, 1)).FloatString(places) + suffix
}

func percent(value string) string { return scaled(value, 0, "%") }

func score(row autotrader.ScoringRow, board string) string {
	var value string
	switch board {
	case "sell", "futures_close":
		return unknown(row.ReduceBasis)
	case "cash_raising":
		return unknown(row.FundingPriority)
	case "futures_short":
		value = row.ShortStrength
	default:
		value = row.BuyStrength
	}
	formatted := scaled(value, 1, "점")
	if number, ok := decimal(value); ok && number.Sign() > 0 {
		return "+" + formatted
	}
	return formatted
}

func decimal(value string) (*big.Rat, bool) {
	if !strings.Contains(value, "/") {
		n, ok := new(big.Rat).SetString(value)
		return n, ok
	}
	if len(value) > 128 {
		return nil, false
	}
	n, ok := new(big.Rat).SetString(value)
	return n, ok
}

func scoreTone(row autotrader.ScoringRow, board string) string {
	value := row.BuyStrength
	switch board {
	case "futures_short":
		value = row.ShortStrength
	case "sell", "futures_close", "cash_raising":
		return ""
	}
	number, ok := decimal(value)
	if !ok {
		return ""
	}
	if number.Sign() > 0 {
		return "up"
	}
	if number.Sign() < 0 {
		return "down"
	}
	return ""
}
