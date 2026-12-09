package board

import (
	"strings"
	"testing"
)

const plannedOrdersJSON = `[
 {"plan_id":31,"market":"kr","symbol":"005930","plan_version":3,"side":"buy","session":"krx_regular","venue":"KRX","account_type":"mock","mock_only":true,"horizon":"short","quote_currency":"KRW","price_lower":71000.0,"price_upper":71000.0,"quantity":3,"notional":213000,"sell_target_price":74000,"stop_price":69000,"invalidation_price":68000,"valid_until":"2026-12-07T06:30:00+00:00","trigger_kind":"ask_at_or_below","trigger_params":{"price":"71000","max_quote_age_seconds":"3"}},
 {"plan_id":32,"market":"kr","symbol":"000660","plan_version":1,"side":"reduce","session":"krx_regular","venue":"KRX","account_type":"mock","mock_only":true,"horizon":"short","quote_currency":"KRW","price_lower":150000,"price_upper":170000,"quantity":2,"trigger_params":{"target_price":"170000","stop_price":"150000"}},
 {"plan_id":33,"market":"kr_nxt","symbol":"035420","plan_version":1,"side":"buy","session":"nxt_after","venue":"NXT","account_type":"mock","mock_only":true,"horizon":"short","quote_currency":"KRW","price_lower":200000,"quantity":1},
 {"plan_id":34,"market":"kr","symbol":"068270","plan_version":2,"side":"buy","session":"krx_regular","venue":"KRX","account_type":"live","mock_only":false,"horizon":"short","quote_currency":"KRW","price_lower":180000,"quantity":1},
 {"plan_id":35,"market":"binance","symbol":"BTCUSDT","plan_version":1,"side":"buy","session":"crypto_24h","venue":"BINANCE","account_type":"mock","mock_only":true,"horizon":"short","quote_currency":"USDT","price_lower":"91000.5","quantity":"0.001"},
 {"plan_id":36,"market":"us","symbol":"AAPL","plan_version":1,"side":"buy","session":"us_regular","venue":"NASDAQ","account_type":"mock","mock_only":true,"horizon":"short","quote_currency":"USD","price_lower":"190.12","quantity":"1"}
]`

const executionChildrenJSON = `[
 {"intent_id":"i-1","account":"kis_mock","venue":"krx","symbol":"005930","side":"buy","level_plan_id":31,"plan_version":3,"level_plan_leg":"entry","intent_limit_price":71000,"action":"submit","quantity":3,"limit_price_krw":71000,"state":"accepted","broker_order_id":"0000123","requested_at":"2026-12-04T00:01:02+00:00","price_unit":"krw"},
 {"intent_id":"i-2","account":"kis_mock","venue":"krx","symbol":"000660","side":"sell","intent_limit_price":150000,"action":"submit","quantity":"2","limit_price_krw":150000,"state":"refused","refusal_reason":"sellable_unproven","requested_at":"2026-12-04T00:02:00+00:00","price_unit":"krw"},
 {"intent_id":"i-3","account":"toss_live","venue":"us","symbol":"AAPL","side":"buy","intent_limit_price":19012,"action":null,"state":null,"issued_at":"2026-12-03T15:00:00+00:00","price_unit":"usd_cents"}
]`

func activitySources(id string) string {
	switch id {
	case "mock_one":
		return `,"planned_orders":{"available":true,"truncated_markets":["kr_nxt"]},"execution_children":{"available":true},"stratrun_shadow_decisions":{"available":false,"reason":"not_persisted"}`
	case "live_one":
		return `,"planned_orders":{"available":true},"execution_children":{"available":false,"reason":"InsufficientPrivilege"}`
	}
	return ""
}

func strategyArticle(t *testing.T, body, id string) string {
	t.Helper()
	start := strings.Index(body, `id="strategy-`+id+`"`)
	if start < 0 {
		t.Fatalf("no article for %s", id)
	}
	end := strings.Index(body[start:], "</article>")
	return body[start : start+end]
}

func TestStrategyCardShowsPlannedOrdersWithStratrunVerdict(t *testing.T) {
	h, _ := newStrategiesBoard(t, "")
	article := strategyArticle(t, get(h, "/strategies?activity=mock_one").Body.String(), "mock_one")
	for _, want := range []string{
		"<h4>예정 주문",
		"005930", "71,000", "213,000", "74,000", "69,000", "68,000", "2026-12-07 15:30:00 KST",
		"Fillwire stratrun · KRX 모의 매수", "매도호가 ≤ 71,000이면",
		"000660", "축소(매도)", "Fillwire stratrun · KRX 모의 축소", "매수호가 ≥ 170,000 또는 ≤ 150,000", "E1 주문 요청 표",
		"035420", "자동 실행 경로 미확인", "kr_nxt · NXT · nxt_after",
		"068270", "KIS 실계좌 플랜",
		"BTCUSDT", "AT 모의 실행기 · Binance demo",
		"AAPL", "AT 모의 실행기 · Alpaca paper",
		"일부만 표시: kr_nxt 시장은",
	} {
		if !strings.Contains(article, want) {
			t.Errorf("planned orders lack %q", want)
		}
	}
	if strings.Contains(article, "71,000 ~ 71,000") {
		t.Error("equal price bounds must show one price")
	}
}

func TestStrategyCardShowsE1ChildRequestStates(t *testing.T) {
	h, _ := newStrategiesBoard(t, "")
	article := strategyArticle(t, get(h, "/strategies?activity=mock_one").Body.String(), "mock_one")
	for _, want := range []string{
		"<h4>E1 주문 요청</h4>",
		"2026-12-04 09:01:02 KST", "submit · 수량 3 · 71,000원", "브로커 접수", "주문번호 0000123", "플랜 31 v3", "entry",
		"거부", "사유 <code>sellable_unproven</code>",
		"의도 발급 · 미송신", "의도 한도 19012 USD센트",
	} {
		if !strings.Contains(article, want) {
			t.Errorf("E1 children lack %q", want)
		}
	}
}

func TestStrategyCardNeverShowsAMissingOrderSourceAsEmpty(t *testing.T) {
	h, _ := newStrategiesBoard(t, "")
	live := strategyArticle(t, get(h, "/strategies?activity=live_one").Body.String(), "live_one")
	if !strings.Contains(live, "이 전략의 최신 배치에 실행 대상(active) 플랜이 없습니다.") {
		t.Error("an available, empty planned_orders source must say so")
	}
	if !strings.Contains(live, "AT 조회 실패: InsufficientPrivilege") || strings.Contains(live, "발급된 E1 의도가 없습니다") {
		t.Error("an unreadable E1 source must show its failure, not an empty list")
	}

	old := strategyArticle(t, get(h, "/strategies?activity=cand_one").Body.String(), "cand_one")
	for _, want := range []string{"AT가 예정 주문을 아직 제공하지 않습니다.", "AT가 E1 주문 요청을 아직 제공하지 않습니다."} {
		if !strings.Contains(old, want) {
			t.Errorf("an AT without the keys must say %q", want)
		}
	}
}
