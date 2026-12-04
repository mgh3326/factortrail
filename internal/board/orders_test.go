package board

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type orderHistoryFixture struct {
	live, decisions, paper                     at.Result
	livePages, decisionPages, paperPages       map[string]at.Result
	err                                        error
	liveQuery                                  *at.RetroDayParams
	paperQuery                                 *at.ManualPaperOrdersParams
	decisionCalls                              int
	liveCursors, decisionCursors, paperCursors []string
	decisionFrom, decisionTo                   string
}

func (f *orderHistoryFixture) RetroDay(_ context.Context, q *at.RetroDayParams) (at.Result, error) {
	f.liveQuery = q
	cursor := ""
	if q.Cursor != nil {
		cursor = *q.Cursor
	}
	f.liveCursors = append(f.liveCursors, cursor)
	if result, ok := f.livePages[cursor]; ok {
		return result, f.err
	}
	return f.live, f.err
}

func (f *orderHistoryFixture) RetroDecisions(_ context.Context, q *at.RetroDecisionsParams) (at.Result, error) {
	f.decisionCalls++
	f.decisionFrom, f.decisionTo = q.From.Time.Format("2006-01-02"), q.To.Time.Format("2006-01-02")
	cursor := ""
	if q.Cursor != nil {
		cursor = *q.Cursor
	}
	f.decisionCursors = append(f.decisionCursors, cursor)
	if result, ok := f.decisionPages[cursor]; ok {
		return result, nil
	}
	return f.decisions, nil
}

func (f *orderHistoryFixture) ManualPaperOrders(_ context.Context, q *at.ManualPaperOrdersParams) (at.Result, error) {
	f.paperQuery = q
	cursor := ""
	if q.Cursor != nil {
		cursor = *q.Cursor
	}
	f.paperCursors = append(f.paperCursors, cursor)
	if result, ok := f.paperPages[cursor]; ok {
		return result, f.err
	}
	return f.paper, f.err
}

func ordersFixtureData(t *testing.T, raw string) at.Result {
	t.Helper()
	var result at.Result
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func ordersHandler(t *testing.T, source *orderHistoryFixture) http.Handler {
	t.Helper()
	h, err := New(&fixture{}, WithOrderHistory(source))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestOrdersLiveRendersLinkedFillAndWorkingOrder(t *testing.T) {
	source := &orderHistoryFixture{
		live: ordersFixtureData(t, `{
		  "total": null, "next_cursor": "cursor:orders/page+2", "data_as_of":"2026-12-02T06:00:00Z",
		  "data":[
		    {"symbol":"WATCH", "stage":"proposal", "status":"approved"},
		    {"symbol":"SYNBUY", "stage":"order", "status":"partially_filled", "event_ref":"order-secret-1", "event_at":"2026-12-02T01:01:02Z", "price":"12.34500", "quantity":"10", "currency":"KRW"},
		    {"symbol":"SYNBUY", "stage":"fill", "status":"buy_filled", "linked_ref":"order-secret-1", "link_basis":"recorded", "event_at":"2026-12-02T01:04:05Z", "fill_time_basis":"broker_fill_time", "price":"12.34000", "quantity":"4", "currency":"KRW"},
		    {"symbol":"SYNSELL", "stage":"order", "status":"working", "decision_ref":"decision-secret-1", "decision_link_basis":"recorded"},
		    {"symbol":"SYNUNKNOWN", "stage":"order", "status":"unresolved", "decision_ref":"decision-secret-2", "decision_link_basis":"inference"},
		    {"symbol":"SYNOBS", "stage":"fill", "status":"sell_filled", "event_at":"2026-12-02T01:05:06Z", "fill_time_basis":"observed_at"}
		  ]}`),
		decisions: ordersFixtureData(t, `{"total":2,"data":[
		  {"symbol":"SYNSELL","decision_ref":"decision-secret-1","strategy":"swing-test","side":"sell"},
		  {"symbol":"SYNUNKNOWN","decision_ref":"decision-secret-2","strategy":"do-not-infer","side":"sell"}]}`),
		livePages: map[string]at.Result{"cursor:orders/page+2": ordersFixtureData(t, `{"total":6,"data":[]}`)},
	}
	h := ordersHandler(t, source)
	uri := "/orders?mode=live&market=kr&date=2026-12-02"
	body := request(t, h, "GET", uri, false, 200)
	requireText(t, body, "주문·체결", "SYNBUY", "부분 체결", "12.34500 KRW", "12.34000 KRW",
		"주문 기록 2026-12-02 10:01:02 KST", "브로커 체결 2026-12-02 10:04:05 KST",
		"기록 기준 2026-12-02 10:05:06 KST", "SYNSELL", "swing-test", "미체결 · 주문 중", "SYNUNKNOWN", "상태 미확인",
		"일부 원장 자료의 조회 범위를 확인할 수 없습니다.", "cursor=cursor%3Aorders%2Fpage%2B2")
	rejectText(t, body, "WATCH", "order-secret", "decision-secret", "do-not-infer")
	if source.liveQuery.Market != "kr" || source.liveQuery.Date.Format("2006-01-02") != "2026-12-02" || source.decisionCalls != 1 {
		t.Fatal("wrong live read scope")
	}
	sell := request(t, h, "GET", uri+"&side=sell", false, 200)
	requireText(t, sell, "SYNSELL", "SYNOBS")
	rejectText(t, sell, "SYNBUY", "SYNUNKNOWN")
}

func TestOrdersPaperUsesOnlyBoundMockOrders(t *testing.T) {
	source := &orderHistoryFixture{
		paper: ordersFixtureData(t, `{"total":5, "data":[
		  {"symbol":"SYN-COMPLETED","mode":"mock","side":"sell","broker_order_bound":true,"lifecycle_state":"filled","submitted_at":"2026-12-02T03:01:02Z","average_fill_price":"64000.12345678","filled_quantity":"0.10","currency":"USD"},
		  {"symbol":"SYN-PARTIAL","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted","requested_quantity":"0.3","filled_quantity":"0.299999999999999999","currency":"USD"},
		  {"symbol":"SYN-WORKING","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted"},
		  {"symbol":"SYN-PLANNED","mode":"mock","side":"buy","broker_order_bound":false,"lifecycle_state":"planned"},
		  {"symbol":"SYN-LIVE","mode":"live","side":"buy","broker_order_bound":true,"lifecycle_state":"filled"}
		]}`),
	}
	body := request(t, ordersHandler(t, source), "GET", "/orders?mode=paper&venue=alpaca_paper_crypto", false, 200)
	requireText(t, body, "수동·ORB 포함", "SYN-COMPLETED", "전량 체결", "64000.12345678 USD",
		"SYN-PARTIAL", "부분 체결", "0.299999999999999999", "SYN-WORKING", "접수")
	rejectText(t, body, "SYN-PLANNED", "SYN-LIVE", "브로커 체결 2026-12-02 12:01:02")
	if source.liveQuery != nil || string(*source.paperQuery.Venue) != "alpaca_paper_crypto" || source.paperQuery.Cursor != nil {
		t.Fatal("wrong paper read scope")
	}
}

func TestOrdersLiveFollowsDecisionCursorForEarlierDecision(t *testing.T) {
	source := &orderHistoryFixture{
		live: ordersFixtureData(t, `{"total":1,"data":[{"symbol":"SYN","stage":"order","status":"working","event_ref":"ord-1","decision_ref":"dec-1","decision_link_basis":"recorded"}]}`),
		decisionPages: map[string]at.Result{
			"":            ordersFixtureData(t, `{"total":501,"next_cursor":"decisions-2","data":[]}`),
			"decisions-2": ordersFixtureData(t, `{"total":501,"data":[{"symbol":"SYN","decision_ref":"dec-1","strategy":"before-order-day","side":"buy"}]}`),
		},
	}
	body := request(t, ordersHandler(t, source), "GET", "/orders?mode=live&market=kr&date=2026-12-02", false, 200)
	requireText(t, body, "before-order-day")
	if len(source.decisionCursors) != 2 || source.decisionCursors[1] != "decisions-2" || source.decisionFrom >= "2026-12-02" || source.decisionTo != "2026-12-02" {
		t.Fatalf("did not follow decision cursor over earlier dates: cursors=%v window=%s..%s", source.decisionCursors, source.decisionFrom, source.decisionTo)
	}
}

func TestOrdersLiveJoinsAndSumsFillsAcrossPages(t *testing.T) {
	source := &orderHistoryFixture{livePages: map[string]at.Result{
		"":        ordersFixtureData(t, `{"total":3,"next_cursor":"chain-2","data":[{"symbol":"SYN","stage":"order","status":"partially_filled","event_ref":"ord-1","event_at":"2026-12-02T01:00:00Z","quantity":"10"},{"symbol":"SYN","stage":"fill","status":"buy_filled","linked_ref":"ord-1","link_basis":"recorded","quantity":"1.25"}]}`),
		"chain-2": ordersFixtureData(t, `{"total":3,"data":[{"symbol":"SYN","stage":"fill","status":"buy_filled","linked_ref":"ord-1","link_basis":"recorded","quantity":"2.75"}]}`),
	}}
	body := request(t, ordersHandler(t, source), "GET", "/orders?mode=live&market=kr&date=2026-12-02", false, 200)
	requireText(t, body, "4")
	if len(source.liveCursors) != 2 || source.liveCursors[1] != "chain-2" {
		t.Fatalf("did not follow chain cursor: %v", source.liveCursors)
	}
}

func TestOrdersPaperShowsRequestedNotional(t *testing.T) {
	source := &orderHistoryFixture{paper: ordersFixtureData(t, `{"total":1,"data":[{"symbol":"NOTIONAL","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted","requested_notional":"125.5000","currency":"USD"}]}`)}
	body := request(t, ordersHandler(t, source), "GET", "/orders?mode=paper", false, 200)
	requireText(t, body, "NOTIONAL", "125.5000 USD")
}

func TestOrdersPaperUsesNeutralLabelForManualAndORBRows(t *testing.T) {
	source := &orderHistoryFixture{paper: ordersFixtureData(t, `{"total":1,"data":[{"symbol":"ORB","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted","requested_quantity":"1","currency":"USD"}]}`)}
	body := request(t, ordersHandler(t, source), "GET", "/orders?mode=paper", false, 200)
	requireText(t, body, "알파카 모의 (수동·ORB 포함)", "ORB", "주문 (수동·ORB 포함)")
}

func TestOrdersPaperShowsNewestPageFirst(t *testing.T) {
	source := &orderHistoryFixture{paperPages: map[string]at.Result{
		"":        ordersFixtureData(t, `{"total":2,"next_cursor":"paper-2","data":[{"symbol":"OLD","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted","requested_quantity":"1","currency":"USD"}]}`),
		"paper-2": ordersFixtureData(t, `{"total":2,"data":[{"symbol":"NEW","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted","requested_quantity":"2","currency":"USD"}]}`),
	}}
	body := request(t, ordersHandler(t, source), "GET", "/orders?mode=paper", false, 200)
	requireText(t, body, "NEW", "이전 결과")
	rejectText(t, body, "OLD")
}

func TestOrdersReportsSourceErrorAndRejectsInvalidFilters(t *testing.T) {
	source := &orderHistoryFixture{err: errors.New("private upstream failure")}
	h := ordersHandler(t, source)
	body := request(t, h, "GET", "/orders?market=unrecognised", false, 400)
	requireText(t, body, "유효한 시장과 거래일")
	if source.liveQuery != nil {
		t.Fatal("invalid filter called upstream")
	}
	body = request(t, h, "GET", "/orders", false, 502)
	requireText(t, body, "원장 조회 실패")
	rejectText(t, body, "private upstream failure", "이 페이지에서 조회 조건에 맞는 주문·체결 기록이 없습니다")
	request(t, h, "POST", "/orders", false, 405)
}

func TestOrdersShowsMissingSource(t *testing.T) {
	h := handlerFor(t, &fixture{})
	body := request(t, h, "GET", "/orders", false, 503)
	requireText(t, body, "주문 원장 연결이 필요합니다.")
	rejectText(t, body, "이 페이지에서 조회 조건에 맞는 주문·체결 기록이 없습니다")
}
