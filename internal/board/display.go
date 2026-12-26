package board

import (
	"fmt"
	"math"
	"math/big"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/markettime"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type evidenceField struct{ Label, Value string }

func addOnEvidence(values map[string]any, market string) []evidenceField {
	known := []struct {
		label string
		keys  []string
	}{
		{"보유 수량", []string{"held_qty", "held_quantity", "position_qty", "position_quantity", "quantity"}},
		{"평균 단가", []string{"avg_cost", "average_cost", "average_price", "avg_price"}},
		{"미실현 수익률", []string{"unrealized_pct", "unrealized_percent", "unrealized_pnl_pct", "unrealized_return_pct"}},
		{"사유 코드", []string{"reason_codes", "reason_code", "reasons"}},
	}
	seen := make(map[string]bool, len(values))
	fields := make([]evidenceField, 0, len(values))
	for _, group := range known {
		for _, key := range group.keys {
			if value, ok := values[key]; ok {
				fields = append(fields, evidenceField{Label: group.label, Value: displayEvidenceValue(value, key, market)})
				seen[key] = true
				break
			}
		}
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		if !seen[key] {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		fields = append(fields, evidenceField{Label: label(key), Value: evidenceValue(values[key])})
	}
	return fields
}

func displayEvidenceValue(value any, key, market string) string {
	if value == nil {
		return evidenceValue(nil)
	}
	text := fmt.Sprint(value)
	switch key {
	case "held_qty", "held_quantity", "position_qty", "position_quantity", "quantity":
		return displayPlanQuantity(market, &text)
	case "avg_cost", "average_cost", "average_price", "avg_price":
		return displayPlanPriceForMarket(market, "", &text)
	case "unrealized_pct", "unrealized_percent", "unrealized_pnl_pct", "unrealized_return_pct":
		if n, err := strconv.ParseFloat(strings.TrimSuffix(text, "%"), 64); err == nil {
			return fmt.Sprintf("%+.2f%%", n)
		}
	}
	return evidenceValue(value)
}

func evidenceValue(value any) string {
	switch v := value.(type) {
	case nil:
		return "미제공"
	case []string:
		return strings.Join(v, ", ")
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			parts = append(parts, fmt.Sprint(item))
		}
		return strings.Join(parts, ", ")
	default:
		return fmt.Sprint(value)
	}
}

var (
	markets     = []string{"kr", "us", "upbit", "binance"}
	boards      = []string{"buy", "sell", "cash_raising", "futures_close", "futures_short"}
	kst         = markettime.KST
	boardLabels = map[string]string{
		"buy": "매수 후보", "sell": "감축", "cash_raising": "현금 확보",
		"futures_close": "선물 포지션 청산", "futures_short": "선물 숏 후보",
	}
	labels = map[string]string{
		"kr": "국내", "us": "미국", "upbit": "업비트", "binance": "바이낸스",
		"regular": "정규장", "pre_regular": "정규장 전", "post_regular": "정규장 후",
		"continuous": "상시 거래", "closed": "장 종료",
		"momentum": "모멘텀", "flow": "수급", "investor_flow": "투자자 수급", "news": "뉴스",
		"distance_to_support": "지지선 거리", "rsi": "RSI", "rsi_5m": "RSI (5분)", "rsi_5min": "RSI (5분)", "rsi5m": "RSI (5분)", "volatility": "변동성", "turnover": "거래대금",
		"consensus_revision": "컨센서스 변화", "disclosure_direction": "공시 방향",
		"news_direction": "뉴스 방향", "earnings_distance": "실적 발표까지 남은 기간",
		"used": "사용됨", "present_but_stale": "오래된 값 있음", "missing": "데이터 누락",
		"swing_support": "스윙 저점 지지", "atr_support_fallback": "ATR 기반 지지 대체",
		"swing_resistance": "스윙 고점 저항", "atr_target_fallback": "ATR 기반 목표 대체",
		"atr_stop": "ATR 손절 기준", "support_invalidation": "지지 무효화 가격",
		"recent_range_target": "최근 가격 범위 목표", "budget_default": "기본 예산",
		"budget_watchlist": "관심 종목 예산", "watchlist_bounds_applied": "관심 종목 범위 적용",
		"watchlist_max_buy_clamped": "관심 종목 매수 상한 조정", "watchlist_min_sell_raised": "관심 종목 매도 하한 조정",
		"daily_plan_bounds_applied": "일일 계획 범위 적용", "daily_plan_max_buy_clamped": "일일 계획 매수 상한 조정",
		"fx_converted_budget": "환율 변환 예산", "flow_supportive": "수급 긍정", "flow_against": "수급 반대",
		"disclosure_recent_unclassified": "최근 미분류 공시", "consensus_upside": "컨센서스 상승 여력",
		"mock_unlisted_candidate": "미등록 종목 모의 계획", "mock_venue": "모의 거래소",
		"insufficient_history": "과거 데이터 부족", "bars_unavailable": "가격 봉 불러오기 불가",
		"stale_bars": "오래된 가격 봉", "price_missing": "가격 정보 없음", "zone_empty": "가격 구간 없음",
		"risk_too_wide": "위험 범위 과다", "target_too_close": "목표가 근접",
		"budget_below_one_share": "예산이 1주 매수에 부족", "budget_below_min_notional": "최소 주문 금액 미달",
		"calendar_unknown": "거래 일정 미확인", "watchlist_side_sell_only": "관심 종목 매도만 허용",
		"watchlist_max_buy_below_zone":  "관심 종목 매수 상한이 구간 미달",
		"daily_plan_row_not_actionable": "일일 계획 행 실행 불가", "fx_unavailable": "환율 정보 사용 불가",
		"halted_suspect": "거래 정지 의심", "symbol_not_nxt_eligible": "NXT 대상 종목 아님",
		"expiry_passed": "계획 만료됨",
		"no_positions":  "보유 없음", "position_snapshot_unavailable": "포지션 스냅숏 미수신",
		"no_ranked_candidates":          "순위가 매겨진 후보 없음",
		"no_candidate_source_rows":      "후보 원천 데이터 없음",
		"no_stored_usdm_daily_bars":     "저장된 USD-M 일봉 없음",
		"no_sell_candidates":            "감축 후보 없음",
		"no_futures_close_candidates":   "선물 청산 후보 없음",
		"no_cash_raising_candidates":    "현금 확보 후보 없음",
		"no_futures_short_candidates":   "선물 숏 후보 없음",
		"holdings_snapshot_unavailable": "보유 스냅숏 미수신",
		"holdings_snapshot_age_unknown": "보유 스냅숏 시각 미확인",
		"holdings_snapshot_stale":       "오래된 보유 스냅숏",
		"snapshot_unavailable":          "스냅숏을 불러올 수 없음",
		"not_recorded":                  "기록 없음", "no_used_price_factors": "사용된 가격 요인 없음",
		"market_risk": "시장 위험", "missing_data": "데이터 누락",
		"sector_strength": "섹터 강도", "event_direction": "이벤트 방향",
		"intraday_investor_flow": "장중 투자자 수급", "time_unproven": "시각 미증명",
		"not_collected": "수집되지 않음", "not_applicable": "해당 없음",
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

func historicalPlanState(state string) string {
	switch state {
	case "active":
		return "기록 당시 상태 · 활성"
	case "watch":
		return "기록 당시 상태 · 관찰"
	default:
		return "기록 당시 상태 · 미확인"
	}
}

func planExpiry(validUntil *string, cutoff time.Time) string {
	if validUntil == nil || *validUntil == "" {
		return "시각 미제공"
	}
	expiry, err := time.Parse(time.RFC3339Nano, *validUntil)
	if err != nil {
		return *validUntil + " · 시각 형식 확인 불가"
	}
	status := "기준 컷오프 뒤"
	if !expiry.After(cutoff) {
		status = "기준 컷오프까지 만료됨"
	}
	return date(expiry) + " · " + status
}

func planRationale(code string) string {
	if text, ok := labels[code]; ok {
		return text
	}
	return "기타 계획 근거"
}

func chartURL(market, board, symbol string) string {
	if !autotrader.ValidSymbol(symbol) {
		return ""
	}
	var instrument string
	switch market {
	case "kr":
		if len(symbol) == 6 && uppercaseAlnum(symbol) {
			instrument = "KRX:" + symbol
		}
	case "upbit":
		quote, base, ok := strings.Cut(symbol, "-")
		if ok && uppercaseAlnum(base) && oneOf(quote, "KRW", "BTC", "USDT", "USDC", "ETH") {
			instrument = "UPBIT:" + base + quote
		}
	case "binance":
		if uppercaseAlnum(symbol) && binanceSymbolQuote(symbol) != "" {
			instrument = "BINANCE:" + symbol
			if board == "futures_close" || board == "futures_short" {
				instrument += ".P"
			}
		}
	}
	if instrument == "" {
		return ""
	}
	return "https://www.tradingview.com/chart/?" + url.Values{"symbol": {instrument}}.Encode()
}

func uppercaseAlnum(value string) bool {
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'A' || r > 'Z') {
			return false
		}
	}
	return value != ""
}

func oneOf(value string, values ...string) bool {
	for _, candidate := range values {
		if value == candidate {
			return true
		}
	}
	return false
}

// binanceQuoteSuffixes is the one Binance quote list, longest suffix first.
var binanceQuoteSuffixes = []string{"USDT", "USDC", "FDUSD", "BUSD", "TUSD", "BTC", "ETH", "BNB", "EUR", "TRY"}

// binanceQuote resolves the full quote suffix of a Binance symbol, or "".
func binanceSymbolQuote(symbol string) string {
	for _, quote := range binanceQuoteSuffixes {
		if base, ok := strings.CutSuffix(symbol, quote); ok && base != "" {
			return quote
		}
	}
	return ""
}

func date(t time.Time) string {
	return t.In(kst).Format("2006-01-02 15:04 KST")
}

func priceBasis(run *autotrader.ScoringRun) string {
	if run.PriceBasisAt != nil {
		return "가격 기준 " + date(*run.PriceBasisAt)
	}
	if run.PriceBasisReason == "not_recorded" {
		return "가격 기준 미기록"
	}
	if run.PriceBasisReason != "" {
		return "가격 기준 미제공 (" + label(run.PriceBasisReason) + ")"
	}
	return "가격 기준 미제공"
}

func age(t time.Time) string {
	return ageAt(t, time.Now())
}

func ageAt(observed, reference time.Time) string {
	elapsed := reference.Sub(observed)
	if elapsed < 0 {
		return "기준 시각 이후"
	}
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

// derivedPlanReason renders why no derived plan is attached. The upstream
// enum is closed to the codes below; anything else (including empty, which
// means the provider sent no reason) still renders text, never blank.
func derivedPlanReason(reason string) string {
	switch reason {
	case "no_plan_for_run":
		return "해당 회차의 계획 없음"
	case "no_reduce_plan":
		return "감축 계획 없음"
	case "not_applicable_board":
		return "이 보드에는 계획 없음"
	case "row_kind_mismatch":
		return "다른 행 기준 계획"
	case "plan_product_unsupported":
		return "상품 미지원"
	case "source_unavailable":
		return "계획 정보를 불러올 수 없음"
	case "":
		return "사유 미확인"
	default:
		return reason
	}
}

// derivedWatchReasons is the closed Korean vocabulary for a watch plan's
// reason_code (hk 7906 refusal reasons). Unknown codes render as-is so a new
// upstream reason stays visible instead of collapsing to a generic line.
var derivedWatchReasons = map[string]string{
	"symbol_not_nxt_eligible":       "NXT 대상 종목 아님",
	"halted_suspect":                "거래 정지 의심",
	"calendar_unknown":              "거래 일정 미확인",
	"expiry_passed":                 "계획 만료됨",
	"insufficient_history":          "과거 데이터 부족",
	"stale_bars":                    "오래된 가격 봉",
	"price_missing":                 "가격 정보 없음",
	"zone_empty":                    "가격 구간 없음",
	"risk_too_wide":                 "위험 범위 과다",
	"target_too_close":              "목표가 근접",
	"budget_below_one_share":        "예산이 1주 매수에 부족",
	"budget_below_min_notional":     "최소 주문 금액 미달",
	"fx_unavailable":                "환율 정보 사용 불가",
	"daily_plan_row_not_actionable": "일일 계획 행 실행 불가",
	"watchlist_max_buy_below_zone":  "관심 종목 매수 상한이 구간 미달",
	"watchlist_side_sell_only":      "관심 종목 매도만 허용",
	"missing_bars":                  "가격 봉 누락",
	"bars_unavailable":              "가격 봉 불러오기 불가",
	"mock_unlisted_candidate":       "미등록 종목 모의 계획",
	"mock_venue":                    "모의 거래소",
	"long_horizon_hold":             "장기 보유 판단",
}

func derivedWatchReason(code string) string {
	if text, ok := derivedWatchReasons[code]; ok {
		return text
	}
	return code
}

// planValidDate renders a derived plan expiry in KST. The board row shows the
// date only; the cutoff-relative status stays on the symbol page.
func planValidDate(value *string) string {
	if value == nil || *value == "" {
		return "미제공"
	}
	expiry, err := time.Parse(time.RFC3339Nano, *value)
	if err != nil {
		return *value + " · 시각 형식 확인 불가"
	}
	return date(expiry)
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

// recordedUsage reports whether the factor carries a recorded usage state.
// Pre-7673 runs leave usage null with usage_reason not_recorded.
func recordedUsage(factor autotrader.ScoringFactor) bool {
	return factor.Usage != "" && factor.UsageReason != "not_recorded"
}

// usageLabel renders a factor usage state. Unlike label(), which is shared
// with the reason line, a recorded-missing state reads 미사용 (not used)
// while the data-missing reason keeps 데이터 누락.
func usageLabel(usage string) string {
	if usage == "missing" {
		return "미사용"
	}
	return label(usage)
}

// coverage counts the scored factors shown in the detail list. Score-excluded
// observations have their own detail group and do not affect this summary.
func coverage(row autotrader.ScoringRow) string {
	if len(row.Factors) == 0 {
		return "미확인"
	}
	used := 0
	counted := 0
	for name, factor := range row.Factors {
		if scoreExcluded(name) {
			continue
		}
		counted++
		if !recordedUsage(factor) {
			return "미기록"
		}
		if factor.Usage == "used" {
			used++
		}
	}
	if counted == 0 {
		return "미확인"
	}
	return fmt.Sprintf("%d/%d", used, counted)
}

// readiness renders the weighted readiness separately from the used-factor
// count. An unrecorded readiness (pre-7673 runs) is 미기록, never 0.
func readiness(row autotrader.ScoringRow) string {
	if row.Readiness == "" || row.ReadinessReason == "not_recorded" {
		return "미기록"
	}
	return percent(row.Readiness)
}

// readinessTitle keeps the raw readiness string for the tooltip.
func readinessTitle(row autotrader.ScoringRow) string {
	if row.Readiness == "" || row.ReadinessReason == "not_recorded" {
		return ""
	}
	return row.Readiness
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
		{Title: "점수 미반영"},
		{Title: "긍정 기여 · 사용 요인"},
		{Title: "부정 기여 · 사용 요인"},
		{Title: "중립 기여 · 사용 요인"},
		{Title: "기여도 미확인 · 사용 요인"},
		{Title: "오래된 값 있음"},
		{Title: "미사용 요인"},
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
		if scoreExcluded(name) {
			groups[0].Factors = append(groups[0].Factors, view)
			continue
		}
		if !recordedUsage(factor) {
			groups[8].Factors = append(groups[8].Factors, view)
			continue
		}
		switch factor.Usage {
		case "used":
			if score, ok := new(big.Rat).SetString(factor.Percentile); ok {
				switch score.Sign() {
				case 1:
					view.Contribution = "긍정"
					groups[1].Factors = append(groups[1].Factors, view)
				case -1:
					view.Contribution = "부정"
					groups[2].Factors = append(groups[2].Factors, view)
				default:
					view.Contribution = "중립"
					groups[3].Factors = append(groups[3].Factors, view)
				}
			} else {
				view.Contribution = "미확인"
				groups[4].Factors = append(groups[4].Factors, view)
			}
		case "present_but_stale":
			groups[5].Factors = append(groups[5].Factors, view)
		case "missing":
			groups[6].Factors = append(groups[6].Factors, view)
		default:
			groups[8].Factors = append(groups[8].Factors, view)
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

// rawScore returns the exact stored score string for the board.
func rawScore(row autotrader.ScoringRow, board string) string {
	switch board {
	case "sell", "futures_close":
		return row.ReduceBasis
	case "cash_raising":
		return row.FundingPriority
	case "futures_short":
		return row.ShortStrength
	default:
		return row.BuyStrength
	}
}

// scoreTitle keeps the raw score string for the tooltip wherever the board
// formats the exact stored value into a readable one.
func scoreTitle(row autotrader.ScoringRow, board string) string {
	switch board {
	case "sell", "futures_close", "cash_raising":
		return ""
	default:
		if raw := rawScore(row, board); raw != "" && score(row, board) != raw {
			return raw
		}
		return ""
	}
}

func observationFloat(value string) (float64, bool) {
	if strings.Contains(value, "/") || len(value) > 128 {
		return 0, false
	}
	n, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, false
	}
	return n, true
}

// tradedValue formats a turnover value in market currency units: 억/만 for
// KRW markets, K/M for USD markets. Values below the unit thresholds and
// unparseable values stay raw.
func tradedValue(value, market string) string {
	n, ok := observationFloat(value)
	if !ok {
		return value
	}
	abs := math.Abs(n)
	switch market {
	case "kr", "upbit":
		switch {
		case abs >= 1e8:
			return fmt.Sprintf("%.2f억", n/1e8)
		case abs >= 1e4:
			return fmt.Sprintf("%.2f만", n/1e4)
		default:
			return value
		}
	default:
		switch {
		case abs >= 1e6:
			return fmt.Sprintf("%.2fM", n/1e6)
		case abs >= 1e3:
			return fmt.Sprintf("%.2fK", n/1e3)
		default:
			return value
		}
	}
}

// observationText formats a stored observation value into a readable one only
// where the v1 contract scale is known: RSI to 1 decimal, ratio changes to a
// signed 2-decimal percent, volatility to a 2-decimal percent, and turnover
// to market currency units. Everything else stays raw. Sort order is
// unaffected: this only changes display text.
func observationText(name string, observation *autotrader.ScoringObservation, market string) string {
	if observation == nil {
		return "미제공"
	}
	value := observation.Value
	switch name {
	case "rsi", "rsi_5m", "rsi_5min", "rsi5m":
		if n, ok := observationFloat(value); ok {
			return fmt.Sprintf("%.1f", n)
		}
	case "momentum", "distance_to_support", "consensus_revision":
		if n, ok := observationFloat(value); ok {
			return fmt.Sprintf("%+.2f%%", n*100)
		}
	case "volatility":
		if n, ok := observationFloat(value); ok {
			return fmt.Sprintf("%+.2f%%", n*100)
		}
	case "turnover":
		return tradedValue(value, market)
	}
	return value
}

// observationTitle keeps the raw observation string for the tooltip wherever
// the display formats it into a readable value.
func observationTitle(name string, observation *autotrader.ScoringObservation, market string) string {
	if observation == nil {
		return ""
	}
	if formatted := observationText(name, observation, market); formatted != observation.Value {
		return observation.Value
	}
	return ""
}
