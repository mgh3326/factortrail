package board

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// plannedOrderView is one active level plan row as the strategy card shows
// it: what Fillwire stratrun -strategy level_plan would send, and whether it
// would act on the row at all.
type plannedOrderView struct {
	Market, Symbol, Side, Price, Quantity, Notional string
	Target, Stop, Invalidation, ValidUntil          string
	Runner, RunnerDetail                            string
}

// executionChildView is one E1 intent and, when one was sent, its child request.
type executionChildView struct {
	Time, Symbol, Side, Leg, Account, Action string
	Quantity, Price, IntentPrice, State      string
	Refusal, BrokerOrderID, PlanRef          string
}

// sourceNotice explains a missing or unreadable activity source. An empty
// result means the source was read and its list is authoritative.
func sourceNotice(sources map[string]autotrader.StrategyActivitySource, name, absent string) string {
	source, ok := sources[name]
	switch {
	case !ok:
		return absent
	case source.Available:
		return ""
	case source.Reason != "":
		return "AT 조회 실패: " + source.Reason
	default:
		return "AT 조회 실패"
	}
}

func optionalValue(row autotrader.StrategyActivityRow, keys ...string) *string {
	if value := activityValueFrom(row, keys...); value != "" {
		return &value
	}
	return nil
}

func newPlannedOrderView(row autotrader.StrategyActivityRow) plannedOrderView {
	market := activityValueFrom(row, "market")
	currency := activityValueFrom(row, "quote_currency")
	price := func(keys ...string) string {
		return displayPlanPriceForMarket(boardMarket(market), currency, optionalValue(row, keys...))
	}
	trigger := planTriggerParams(row)
	v := plannedOrderView{
		Market: market, Symbol: activityValueFrom(row, "symbol"),
		Quantity:     displayPlanQuantity(boardMarket(market), optionalValue(row, "quantity")),
		Notional:     displayPlanAmountForMarket(boardMarket(market), currency, optionalValue(row, "notional")),
		Invalidation: price("invalidation_price"),
		ValidUntil:   activityTime(activityValueFrom(row, "valid_until")),
	}
	side := activityValueFrom(row, "side")
	switch side {
	case "buy":
		v.Side = "매수"
		v.Price = price("price_lower", "buy_limit_price")
		if upper := activityValueFrom(row, "price_upper"); upper != "" && upper != activityValueFrom(row, "price_lower") {
			v.Price += " ~ " + price("price_upper")
		}
		v.Target, v.Stop = price("sell_target_price"), price("stop_price")
	case "reduce":
		v.Side = "축소(매도)"
		v.Price = "체결 시점 매수호가"
		v.Target = displayPlanPriceForMarket(boardMarket(market), currency, nonEmpty(trigger["target_price"]))
		v.Stop = displayPlanPriceForMarket(boardMarket(market), currency, nonEmpty(trigger["stop_price"]))
	default:
		v.Side = unknown(side)
		v.Price = price("price_lower", "buy_limit_price")
		v.Target, v.Stop = price("sell_target_price"), price("stop_price")
	}
	v.Runner, v.RunnerDetail = stratrunVerdict(row, side, trigger, market, currency)
	return v
}

// stratrunVerdict mirrors the eligibility rules of Fillwire stratrun
// -strategy level_plan (compileV3LevelPlanFor) as a reading aid. The runner
// remains the authority; a row it rejects for a finer reason (trigger
// parameters, price method) is labelled by the closest rule here.
func stratrunVerdict(row autotrader.StrategyActivityRow, side string, trigger map[string]string, market, currency string) (string, string) {
	venue, session := activityValueFrom(row, "venue"), activityValueFrom(row, "session")
	if market != "kr" || venue != "KRX" || session != "krx_regular" || activityValueFrom(row, "quote_currency") != "KRW" {
		return "stratrun 대상 아님", "KRX 정규장 KRW 플랜만 실행 (" + unknown(venue) + " · " + unknown(session) + ")"
	}
	if horizon := activityValueFrom(row, "horizon"); horizon != "short" {
		return "stratrun 대상 아님", "단기(short) 플랜만 실행 (horizon " + unknown(horizon) + ")"
	}
	account, mockOnly := activityValueFrom(row, "account_type"), string(row["mock_only"]) == "true"
	switch {
	case account == "mock" && mockOnly:
		switch side {
		case "buy":
			trig := displayPlanPriceForMarket("kr", currency, nonEmpty(trigger["price"]))
			return "모의 매수 대기", "매도호가 ≤ " + trig + "이면 지정가 주문 (shadow는 기록만, mock -confirm은 E1 송신)"
		case "reduce":
			return "모의 매도 차단", "sellable_unproven: 모의 보유·매도가능 수량을 확인할 수 없어 shadow 기록만"
		}
	case account == "live" && !mockOnly:
		return "실계좌 플랜", "-allow-live와 레지스트리 live 단계일 때만 AT가 의도를 발급"
	}
	return "stratrun 대상 아님", "계좌 유형 " + unknown(account) + " · mock_only " + unknown(string(row["mock_only"]))
}

func planTriggerParams(row autotrader.StrategyActivityRow) map[string]string {
	params := map[string]string{}
	raw, ok := row["trigger_params"]
	if !ok {
		return params
	}
	var values map[string]json.RawMessage
	if json.Unmarshal(raw, &values) != nil {
		return params
	}
	for key, value := range values {
		var text string
		if json.Unmarshal(value, &text) == nil {
			params[key] = text
			continue
		}
		var number json.Number
		if json.Unmarshal(value, &number) == nil {
			params[key] = number.String()
		}
	}
	return params
}

func nonEmpty(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// boardMarket maps a plan market to the number display's market family.
func boardMarket(market string) string {
	switch market {
	case "kr", "kr_nxt":
		return "kr"
	case "us", "us_day":
		return "us"
	default:
		return market
	}
}

func newExecutionChildView(row autotrader.StrategyActivityRow) executionChildView {
	unit := activityValueFrom(row, "price_unit")
	money := func(key string) string {
		value := activityValueFrom(row, key)
		if value == "" {
			return "미제공"
		}
		if unit == "usd_cents" {
			return trimDecimal(value) + " USD센트"
		}
		return displayNumber(value, "KRW", displayPrice) + "원"
	}
	v := executionChildView{
		Time:    activityTime(activityValueFrom(row, "requested_at", "issued_at", "created_at")),
		Symbol:  activityValueFrom(row, "symbol"),
		Side:    unknown(activityValueFrom(row, "side")),
		Leg:     activityValueFrom(row, "level_plan_leg"),
		Account: unknown(strings.TrimSpace(activityValueFrom(row, "account") + " " + activityValueFrom(row, "venue"))),
		Action:  activityValueFrom(row, "action"),
		Quantity: func() string {
			if q := activityValueFrom(row, "quantity"); q != "" {
				return q
			}
			return "미제공"
		}(),
		Price: money("limit_price_krw"), IntentPrice: money("intent_limit_price"),
		Refusal:       activityValueFrom(row, "refusal_reason"),
		BrokerOrderID: activityValueFrom(row, "broker_order_id"),
	}
	if plan := activityValueFrom(row, "level_plan_id"); plan != "" {
		v.PlanRef = "플랜 " + plan
		if version := activityValueFrom(row, "plan_version"); version != "" {
			v.PlanRef += " v" + version
		}
	}
	v.State = childState(activityValueFrom(row, "state"), v.Action == "")
	return v
}

// childState names the E1 write-ahead journal state of a child request.
func childState(state string, noChild bool) string {
	if noChild {
		return "의도 발급 · 미송신"
	}
	switch state {
	case "sending":
		return "송신 중 (결과 미기록)"
	case "accepted":
		return "브로커 접수"
	case "refused":
		return "거부"
	case "uncertain":
		return "불확실 · 대사 필요"
	default:
		return "상태 미확인 (" + unknown(state) + ")"
	}
}

// activityTime shows an AT timestamp in KST, and the raw value when it does
// not parse.
func activityTime(value string) string {
	if value == "" {
		return "미확인"
	}
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return value
	}
	return priceTime(t)
}
