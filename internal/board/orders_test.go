package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strings"
	"testing"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type orderHistoryFixture struct {
	live, decisions, paper                     at.Result
	livePages, decisionPages, paperPages       map[string]at.Result
	decisionWindowPages                        map[string]at.Result
	liveErrors                                 map[string]error
	err                                        error
	liveQuery                                  *at.RetroDayParams
	paperQuery                                 *at.ManualPaperOrdersParams
	decisionCalls                              int
	liveCursors, decisionCursors, paperCursors []string
	decisionFrom, decisionTo                   string
	decisionSymbols                            []string
}

func (f *orderHistoryFixture) RetroDay(_ context.Context, q *at.RetroDayParams) (at.Result, error) {
	f.liveQuery = q
	cursor := ""
	if q.Cursor != nil {
		cursor = *q.Cursor
	}
	f.liveCursors = append(f.liveCursors, cursor)
	if err, ok := f.liveErrors[cursor]; ok {
		return at.Result{}, err
	}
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
	symbol := ""
	if q.Symbol != nil {
		symbol = *q.Symbol
	}
	f.decisionSymbols = append(f.decisionSymbols, symbol)
	key := f.decisionFrom + "|" + f.decisionTo + "|" + symbol + "|" + cursor
	if result, ok := f.decisionWindowPages[key]; ok {
		return result, nil
	}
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
		livePages: map[string]at.Result{"cursor:orders/page+2": ordersFixtureData(t, `{"total":6,"data_as_of":"2026-12-02T06:00:00Z","data":[]}`)},
	}
	h := ordersHandler(t, source)
	uri := "/orders?detail=1&mode=live&market=kr&date=2026-12-02"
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
	body := request(t, ordersHandler(t, source), "GET", "/orders?detail=1&mode=paper&venue=alpaca_paper_crypto", false, 200)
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
		decisionWindowPages: map[string]at.Result{
			"2026-11-03|2026-12-02|SYN|":            ordersFixtureData(t, `{"total":5000,"data":[]}`),
			"2026-11-18|2026-12-02|SYN|":            ordersFixtureData(t, `{"total":501,"next_cursor":"decisions-2","data":[]}`),
			"2026-11-18|2026-12-02|SYN|decisions-2": ordersFixtureData(t, `{"total":501,"data":[{"symbol":"SYN","decision_ref":"dec-1","strategy":"before-order-day","side":"buy"}]}`),
		},
	}
	body := request(t, ordersHandler(t, source), "GET", "/orders?detail=1&mode=live&market=kr&date=2026-12-02", false, 200)
	requireText(t, body, "before-order-day")
	if len(source.decisionCursors) != 3 || source.decisionCursors[2] != "decisions-2" || source.decisionFrom != "2026-11-18" || source.decisionTo != "2026-12-02" {
		t.Fatalf("did not split capped window and follow its cursor: cursors=%v window=%s..%s", source.decisionCursors, source.decisionFrom, source.decisionTo)
	}
	for _, symbol := range source.decisionSymbols {
		if symbol != "SYN" {
			t.Fatalf("decision lookup omitted symbol filter: %v", source.decisionSymbols)
		}
	}
}

func orderRowHTML(t *testing.T, body, symbol string) string {
	t.Helper()
	start := strings.Index(body, `<th scope="row">`+symbol+`</th>`)
	if start < 0 {
		t.Fatalf("order row %q not found", symbol)
	}
	end := strings.Index(body[start:], "</tr>")
	if end < 0 {
		t.Fatalf("order row %q was not closed", symbol)
	}
	return body[start : start+end]
}

func requireFilledCell(t *testing.T, body, symbol, quantity string) {
	t.Helper()
	if !strings.Contains(orderRowHTML(t, body, symbol), "<td>"+quantity+"</td>") {
		t.Fatalf("order row %q does not contain filled quantity cell %q", symbol, quantity)
	}
}

func TestOrdersLiveFindsFillOnSecondChainPage(t *testing.T) {
	asOf := "2026-12-02T06:00:00Z"
	source := &orderHistoryFixture{livePages: map[string]at.Result{
		"":        ordersFixtureData(t, `{"total":2,"data_as_of":"`+asOf+`","next_cursor":"chain-2","data":[{"symbol":"SYN-PAGE2","stage":"order","status":"partially_filled","event_ref":"ord-page2","quantity":"9"}]}`),
		"chain-2": ordersFixtureData(t, `{"total":2,"data_as_of":"`+asOf+`","data":[{"symbol":"SYN-PAGE2","stage":"fill","status":"buy_filled","event_ref":"fill-page2","linked_ref":"ord-page2","link_basis":"recorded","quantity":"0.875"}]}`),
	}}
	body := request(t, ordersHandler(t, source), "GET", "/orders?detail=1&mode=live&market=kr&date=2026-12-02", false, 200)
	requireFilledCell(t, body, "SYN-PAGE2", "0.875")
}

func TestOrdersLiveSumsTwoDistinctFills(t *testing.T) {
	asOf := "2026-12-02T06:00:00Z"
	source := &orderHistoryFixture{livePages: map[string]at.Result{
		"":        ordersFixtureData(t, `{"total":3,"data_as_of":"`+asOf+`","next_cursor":"chain-2","data":[{"symbol":"SYN-SUM","stage":"order","status":"partially_filled","event_ref":"ord-sum","quantity":"10"},{"symbol":"SYN-SUM","stage":"fill","status":"buy_filled","event_ref":"fill-a","linked_ref":"ord-sum","link_basis":"recorded","quantity":"1.25"}]}`),
		"chain-2": ordersFixtureData(t, `{"total":3,"data_as_of":"`+asOf+`","data":[{"symbol":"SYN-SUM","stage":"fill","status":"buy_filled","event_ref":"fill-b","linked_ref":"ord-sum","link_basis":"recorded","quantity":"2.75"}]}`),
	}}
	body := request(t, ordersHandler(t, source), "GET", "/orders?detail=1&mode=live&market=kr&date=2026-12-02", false, 200)
	requireFilledCell(t, body, "SYN-SUM", "4")
}

func TestOrdersLiveDeduplicatesFillSeenAcrossFreshPages(t *testing.T) {
	asOf := "2026-12-02T06:00:00Z"
	fill := `{"symbol":"SYN-BOUNDARY","stage":"fill","status":"buy_filled","event_ref":"stable-fill-ref","linked_ref":"ord-boundary","link_basis":"recorded","quantity":"4"}`
	source := &orderHistoryFixture{livePages: map[string]at.Result{
		"":        ordersFixtureData(t, `{"total":3,"data_as_of":"`+asOf+`","next_cursor":"chain-2","data":[{"symbol":"SYN-BOUNDARY","stage":"order","status":"partially_filled","event_ref":"ord-boundary","quantity":"10"},`+fill+`]} `),
		"chain-2": ordersFixtureData(t, `{"total":3,"data_as_of":"`+asOf+`","data":[`+fill+`]}`),
	}}
	body := request(t, ordersHandler(t, source), "GET", "/orders?detail=1&mode=live&market=kr&date=2026-12-02", false, 200)
	requireFilledCell(t, body, "SYN-BOUNDARY", "4")
}

func TestOrdersLivePreservesPageWhenFillEnrichmentFails(t *testing.T) {
	asOf := "2026-12-02T06:00:00Z"
	source := &orderHistoryFixture{
		livePages:  map[string]at.Result{"": ordersFixtureData(t, `{"total":2,"data_as_of":"`+asOf+`","next_cursor":"chain-2","data":[{"symbol":"SYN-SURVIVES","stage":"order","status":"partially_filled","event_ref":"ord-survives","quantity":"10"},{"symbol":"SYN-SURVIVES","stage":"fill","status":"buy_filled","event_ref":"fill-local","linked_ref":"ord-survives","link_basis":"recorded","quantity":"3"}]}`)},
		liveErrors: map[string]error{"chain-2": errors.New("page two timeout")},
	}
	body := request(t, ordersHandler(t, source), "GET", "/orders?detail=1&mode=live&market=kr&date=2026-12-02", false, 200)
	requireText(t, body, "SYN-SURVIVES", "일부 원장 자료의 조회 범위를 확인할 수 없습니다.")
	rejectText(t, body, "원장 조회 실패")
	if row := orderRowHTML(t, body, "SYN-SURVIVES"); strings.Contains(row, "<td>3</td>") {
		t.Fatalf("partial enrichment displayed an unverified fill total: %s", row)
	}
}

func TestOrdersPaperShowsRequestedNotional(t *testing.T) {
	source := &orderHistoryFixture{paper: ordersFixtureData(t, `{"total":1,"data":[{"symbol":"NOTIONAL","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted","requested_notional":"125.5000","currency":"USD"}]}`)}
	body := request(t, ordersHandler(t, source), "GET", "/orders?detail=1&mode=paper", false, 200)
	requireText(t, body, "NOTIONAL", "125.5000 USD")
}

func TestOrdersPaperUsesNeutralLabelForManualAndORBRows(t *testing.T) {
	source := &orderHistoryFixture{paper: ordersFixtureData(t, `{"total":1,"data":[{"symbol":"ORB","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted","requested_quantity":"1","currency":"USD"}]}`)}
	body := request(t, ordersHandler(t, source), "GET", "/orders?detail=1&mode=paper", false, 200)
	requireText(t, body, "알파카 모의 (수동·ORB 포함)", "ORB", "주문 (수동·ORB 포함)")
}

func TestOrdersPaperShowsNewestPageFirst(t *testing.T) {
	source := &orderHistoryFixture{paperPages: map[string]at.Result{
		"":        ordersFixtureData(t, `{"total":3,"next_cursor":"paper-2","data":[{"symbol":"OLDEST","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted","requested_quantity":"1","currency":"USD"}]}`),
		"paper-2": ordersFixtureData(t, `{"total":3,"next_cursor":"paper-3","data":[{"symbol":"MIDDLE","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted","requested_quantity":"2","currency":"USD"}]}`),
		"paper-3": ordersFixtureData(t, `{"total":3,"data":[{"symbol":"NEWEST","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted","requested_quantity":"3","currency":"USD"}]}`),
	}}
	body := request(t, ordersHandler(t, source), "GET", "/orders?detail=1&mode=paper", false, 200)
	requireText(t, body, "NEWEST", "cursor=paper-2")
	rejectText(t, body, "OLDEST", "MIDDLE")
	explicitNewest := request(t, ordersHandler(t, source), "GET", "/orders?detail=1&mode=paper&cursor=paper-3", false, 200)
	requireText(t, explicitNewest, "NEWEST")
	rejectText(t, explicitNewest, "OLDEST", "MIDDLE")

	middle := request(t, ordersHandler(t, source), "GET", "/orders?detail=1&mode=paper&cursor=paper-2", false, 200)
	requireText(t, middle, "MIDDLE", "paper_page=first")
	rejectText(t, middle, "OLDEST", "NEWEST")
	oldest := request(t, ordersHandler(t, source), "GET", "/orders?detail=1&mode=paper&paper_page=first", false, 200)
	requireText(t, oldest, "OLDEST")
	rejectText(t, oldest, "MIDDLE", "NEWEST")
}

func TestOrdersPaperWalksBeyondTwentyPagesAndReversesNewestPage(t *testing.T) {
	source := &orderHistoryFixture{paperPages: map[string]at.Result{}}
	for pageNo := 0; pageNo < 21; pageNo++ {
		cursor := ""
		if pageNo > 0 {
			cursor = fmt.Sprintf("paper-%d", pageNo)
		}
		var next string
		if pageNo < 20 {
			next = fmt.Sprintf(",\"next_cursor\":\"paper-%d\"", pageNo+1)
		}
		data := fmt.Sprintf(`[{"symbol":"PAGE-%02d","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted","requested_quantity":"1","currency":"USD"}]`, pageNo)
		if pageNo == 20 {
			data = `[{"symbol":"OLDER-SAME-PAGE","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted","requested_quantity":"1","currency":"USD"},{"symbol":"NEWEST","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted","requested_quantity":"1","currency":"USD"}]`
		}
		raw := fmt.Sprintf(`{"total":2001%s,"data":%s}`, next, data)
		if pageNo == 20 {
			raw = fmt.Sprintf(`{"total":2001,"data":%s}`, data)
		}
		source.paperPages[cursor] = ordersFixtureData(t, raw)
	}
	body := request(t, ordersHandler(t, source), "GET", "/orders?detail=1&mode=paper", false, 200)
	requireText(t, body, "NEWEST", "OLDER-SAME-PAGE")
	if strings.Index(body, "NEWEST") > strings.Index(body, "OLDER-SAME-PAGE") {
		t.Fatal("newest row did not lead the last page")
	}
	if len(source.paperCursors) != 21 {
		t.Fatalf("history stopped before its final page: fetched %d pages", len(source.paperCursors))
	}
}

func TestOrdersReportsSourceErrorAndRejectsInvalidFilters(t *testing.T) {
	source := &orderHistoryFixture{err: errors.New("private upstream failure")}
	h := ordersHandler(t, source)
	body := request(t, h, "GET", "/orders?market=unrecognised", false, 400)
	requireText(t, body, "유효한 시장과 거래일")
	if source.liveQuery != nil {
		t.Fatal("invalid filter called upstream")
	}
	body = request(t, h, "GET", "/orders?detail=1", false, 502)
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

func TestOrdersFirstScreenDefersLedgerReads(t *testing.T) {
	source := &orderHistoryFixture{}
	h := ordersHandler(t, source)
	for _, path := range []string{"/orders", "/orders?mode=paper"} {
		body := request(t, h, "GET", path, false, 200)
		requireText(t, body, "주문·체결 상세 조회")
	}
	if source.liveQuery != nil || source.paperQuery != nil || source.decisionCalls != 0 {
		t.Fatalf("first screen called order history: live=%v paper=%v decisions=%d", source.liveQuery, source.paperQuery, source.decisionCalls)
	}
}

type orderPageLink struct {
	Text, Href string
}

func orderPageLinks(t *testing.T, body string) ([]orderPageLink, bool) {
	t.Helper()
	const open = `<nav class="order-pages" aria-label="주문·체결 페이지">`
	start := strings.Index(body, open)
	if start < 0 {
		return nil, false
	}
	nav := body[start+len(open):]
	end := strings.Index(nav, "</nav>")
	if end < 0 {
		t.Fatal("order-pages nav is not closed")
	}
	nav = nav[:end]
	var links []orderPageLink
	for nav != "" {
		if !strings.HasPrefix(nav, `<a href="`) {
			t.Fatalf("unexpected order-pages markup: %q", nav)
		}
		nav = strings.TrimPrefix(nav, `<a href="`)
		hrefEnd := strings.Index(nav, `">`)
		if hrefEnd < 0 {
			t.Fatalf("order-pages link href is not closed: %q", nav)
		}
		href := html.UnescapeString(nav[:hrefEnd])
		nav = nav[hrefEnd+2:]
		textEnd := strings.Index(nav, "</a>")
		if textEnd < 0 {
			t.Fatalf("order-pages link is not closed: %q", nav)
		}
		links = append(links, orderPageLink{Text: nav[:textEnd], Href: href})
		nav = nav[textEnd+len("</a>"):]
	}
	return links, true
}

func paperPagedOrders(t *testing.T, pages int) (*orderHistoryFixture, []string) {
	t.Helper()
	source := &orderHistoryFixture{paperPages: map[string]at.Result{}}
	cursors := make([]string, pages)
	for page := range pages {
		if page > 0 {
			cursors[page] = fmt.Sprintf("page-%d", page)
		}
		next := ""
		if page+1 < pages {
			next = fmt.Sprintf(`,"next_cursor":"page-%d"`, page+1)
		}
		source.paperPages[cursors[page]] = ordersFixtureData(t, fmt.Sprintf(
			`{"total":%d%s,"data":[{"symbol":"PAGE-%d","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted","requested_quantity":"1","currency":"USD"}]}`,
			pages, next, page))
	}
	return source, cursors
}

func paperPagePath(cursors []string, page int) string {
	path := "/orders?detail=1&mode=paper&side=buy&venue=alpaca_paper_crypto"
	switch {
	case page == len(cursors)-1:
	case page == 0:
		path += "&paper_page=first"
	default:
		path += "&cursor=" + cursors[page]
	}
	return path
}

func TestOrdersPaperPageLinksMatchTable(t *testing.T) {
	const base = "/orders?detail=1&mode=paper&side=buy&venue=alpaca_paper_crypto"
	oldest := base + "&paper_page=first"
	cases := []struct {
		name  string
		pages int
		page  int
		links []orderPageLink
	}{
		{"only one page", 1, 0, nil},
		{"two pages newest", 2, 1, []orderPageLink{{"이전 결과", oldest}}},
		{"two pages oldest", 2, 0, []orderPageLink{{"최신 결과", base}}},
		{"four pages newest", 4, 3, []orderPageLink{{"이전 결과", "/orders?cursor=page-2&detail=1&mode=paper&side=buy&venue=alpaca_paper_crypto"}, {"가장 오래된 결과", oldest}}},
		{"four pages interior", 4, 2, []orderPageLink{{"최신 결과", base}, {"이전 결과", "/orders?cursor=page-1&detail=1&mode=paper&side=buy&venue=alpaca_paper_crypto"}, {"가장 오래된 결과", oldest}}},
		{"four pages page one", 4, 1, []orderPageLink{{"최신 결과", base}, {"이전 결과", oldest}}},
		{"four pages oldest", 4, 0, []orderPageLink{{"최신 결과", base}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source, cursors := paperPagedOrders(t, tc.pages)
			body := request(t, ordersHandler(t, source), "GET", paperPagePath(cursors, tc.page), false, 200)
			got, found := orderPageLinks(t, body)
			if found != (len(tc.links) > 0) {
				t.Fatalf("order-pages nav presence = %v, want %v", found, len(tc.links) > 0)
			}
			if len(got) != len(tc.links) {
				t.Fatalf("order-pages links = %+v, want %+v", got, tc.links)
			}
			for i := range tc.links {
				if got[i] != tc.links[i] {
					t.Fatalf("order-pages link %d = %+v, want %+v", i, got[i], tc.links[i])
				}
			}
			requireText(t, body, fmt.Sprintf(`<th scope="row">PAGE-%d</th>`, tc.page))
		})
	}
}

func TestOrdersPaperIncompleteWalkLinksUseReadPages(t *testing.T) {
	const base = "/orders?detail=1&mode=paper&side=buy&venue=alpaca_paper_crypto"
	row := func(symbol string) string {
		return fmt.Sprintf(`{"symbol":"%s","mode":"mock","side":"buy","broker_order_bound":true,"lifecycle_state":"submitted","requested_quantity":"1","currency":"USD"}`, symbol)
	}
	source := &orderHistoryFixture{paperPages: map[string]at.Result{
		"":       ordersFixtureData(t, `{"total":2,"next_cursor":"page-1","data":[`+row("PAGE-0")+`]}`),
		"page-1": ordersFixtureData(t, `{"total":2,"next_cursor":"page-1","data":[`+row("PAGE-1")+`]}`),
	}}
	body := request(t, ordersHandler(t, source), "GET", base, false, 200)
	requireText(t, body, "일부 원장 자료의 조회 범위를 확인할 수 없습니다.", `<th scope="row">PAGE-1</th>`)
	links, found := orderPageLinks(t, body)
	if !found {
		t.Fatal("incomplete paper walk rendered no order-pages nav")
	}
	want := []orderPageLink{{"이전 결과", base + "&paper_page=first"}}
	if len(links) != len(want) || links[0] != want[0] {
		t.Fatalf("incomplete paper walk links = %+v, want %+v", links, want)
	}
	if len(source.paperCursors) != 2 {
		t.Fatalf("paper walk fetched %d pages, want 2", len(source.paperCursors))
	}
}

func TestOrdersPaperFollowsNewestLinkFromOlderPage(t *testing.T) {
	source, cursors := paperPagedOrders(t, 4)
	h := ordersHandler(t, source)
	base := "/orders?detail=1&mode=paper&side=buy&venue=alpaca_paper_crypto"
	body := request(t, h, "GET", paperPagePath(cursors, 1), false, 200)
	requireText(t, body, `<th scope="row">PAGE-1</th>`)
	links, found := orderPageLinks(t, body)
	if !found {
		t.Fatal("older page has no order-pages nav")
	}
	var newest string
	for _, link := range links {
		if link.Text == "최신 결과" {
			newest = link.Href
		}
	}
	if newest == "" {
		t.Fatalf("older page has no 최신 결과 link: %+v", links)
	}
	if !strings.HasPrefix(newest, base) {
		t.Fatalf("최신 결과 href %q did not keep venue and side", newest)
	}
	followed := request(t, h, "GET", newest, false, 200)
	requireText(t, followed, `<th scope="row">PAGE-3</th>`)
	rejectText(t, followed, "PAGE-0", "PAGE-1", "PAGE-2")
}

func TestOrdersLivePinsNavMarkup(t *testing.T) {
	asOf := "2026-12-02T06:00:00Z"
	source := &orderHistoryFixture{livePages: map[string]at.Result{
		"":       ordersFixtureData(t, `{"total":2,"data_as_of":"`+asOf+`","next_cursor":"live-2","data":[]}`),
		"live-2": ordersFixtureData(t, `{"total":2,"data_as_of":"`+asOf+`","next_cursor":"live-3","data":[]}`),
		"live-3": ordersFixtureData(t, `{"total":2,"data_as_of":"`+asOf+`","data":[]}`),
	}}
	body := request(t, ordersHandler(t, source), "GET", "/orders?detail=1&mode=live&market=kr&date=2026-12-02&cursor=live-2", false, 200)
	want := `<nav class="order-pages" aria-label="주문·체결 페이지"><a href="/orders?date=2026-12-02&amp;detail=1&amp;market=kr&amp;mode=live&amp;side=">처음</a><a href="/orders?cursor=live-3&amp;date=2026-12-02&amp;detail=1&amp;market=kr&amp;mode=live&amp;side=">다음 결과</a></nav>`
	if !strings.Contains(body, want) {
		t.Fatalf("live order-pages nav markup changed:\nwant %s\nbody %s", want, body)
	}
}
