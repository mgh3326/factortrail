package board

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

// OrderHistorySource reads retrospective evidence without broker credentials.
type OrderHistorySource interface {
	RetroDay(context.Context, *autotrader.RetroDayParams) (autotrader.Result, error)
	RetroDecisions(context.Context, *autotrader.RetroDecisionsParams) (autotrader.Result, error)
	ManualPaperOrders(context.Context, *autotrader.ManualPaperOrdersParams) (autotrader.Result, error)
}

func WithOrderHistory(source OrderHistorySource) Option {
	return func(s *server) { s.orderHistory = source }
}

type orderPage[T any] struct {
	Data       []T        `json:"data"`
	DataAsOf   *time.Time `json:"data_as_of"`
	Total      *int       `json:"total"`
	NextCursor *string    `json:"next_cursor"`
}

func decodeOrderPage[T any](result autotrader.Result, upstreamErr error) (orderPage[T], error) {
	var page orderPage[T]
	if upstreamErr != nil {
		return page, upstreamErr
	}
	body, err := json.Marshal(result)
	if err != nil {
		return page, err
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return page, err
	}
	if page.Data == nil {
		return page, errors.New("missing order history data")
	}
	return page, nil
}

type orderRow struct {
	Kind, Symbol, Side, State, Strategy      string
	RequestedQty, FilledQty, Price, Currency string
	OrderTime, BrokerFillTime, EvidenceTime  string
}

type ordersView struct {
	Mode, Market, Venue, Side, Day        string
	Notice, DataAsOf, First, Next, Oldest string
	Incomplete, Open                      bool
	Rows                                  []orderRow
}

func (s server) ordersPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	v := ordersView{Mode: q.Get("mode"), Market: q.Get("market"), Venue: q.Get("venue"), Side: q.Get("side"), Day: q.Get("date")}
	if v.Mode == "" {
		v.Mode = "live"
	}
	if v.Market == "" {
		v.Market = "kr"
	}
	if v.Venue == "" {
		v.Venue = "alpaca_paper"
	}
	if v.Day == "" {
		v.Day = time.Now().In(kst).Format(time.DateOnly)
	}
	day, dateErr := time.Parse(time.DateOnly, v.Day)
	switch {
	case v.Mode != "live" && v.Mode != "paper":
		v.Notice = "유효한 계좌 유형을 선택해 주세요."
	case v.Mode == "live" && (dateErr != nil || (v.Market != "kr" && v.Market != "us" && v.Market != "crypto")):
		v.Notice = "유효한 시장과 거래일을 선택해 주세요."
	case v.Mode == "paper" && v.Venue != "alpaca_paper" && v.Venue != "alpaca_paper_crypto":
		v.Notice = "유효한 알파카 모의 계좌 유형을 선택해 주세요."
	case v.Side != "" && v.Side != "buy" && v.Side != "sell" && v.Side != "unknown":
		v.Notice = "유효한 주문 방향을 선택해 주세요."
	}
	if v.Notice != "" {
		s.render(w, r, "orders", v, http.StatusBadRequest)
		return
	}
	if s.orderHistory == nil {
		v.Notice = "주문 원장 연결이 필요합니다."
		s.render(w, r, "orders", v, http.StatusServiceUnavailable)
		return
	}
	v.Open = q.Get("detail") == "1" || q.Get("cursor") != "" || q.Get("paper_page") != ""
	if !v.Open {
		s.render(w, r, "orders", v, http.StatusOK)
		return
	}
	var cursor *string
	if c := q.Get("cursor"); c != "" {
		cursor = &c
		v.First = v.pageURL(nil)
	}
	limit := 100
	ctx := r.Context()
	var err error
	if v.Mode == "live" {
		err = s.readLiveOrders(ctx, &v, &autotrader.RetroDayParams{
			Market: v.Market, Date: openapi_types.Date{Time: day}, Limit: &limit, Cursor: cursor,
		})
	} else {
		venue := autotrader.ManualPaperOrdersParamsVenue(v.Venue)
		err = s.readPaperOrders(ctx, &v, &autotrader.ManualPaperOrdersParams{Venue: &venue, Limit: &limit, Cursor: cursor}, q.Get("paper_page") == "first")
	}
	status := http.StatusOK
	if err != nil {
		v.Notice = "원장 조회 실패 · 주문과 체결을 확인할 수 없습니다."
		status = http.StatusBadGateway
	}
	s.render(w, r, "orders", v, status)
}

func (v ordersView) pageURL(cursor *string) string {
	q := url.Values{"mode": {v.Mode}, "side": {v.Side}, "detail": {"1"}}
	if v.Mode == "live" {
		q.Set("market", v.Market)
		q.Set("date", v.Day)
	} else {
		q.Set("venue", v.Venue)
	}
	if cursor != nil {
		q.Set("cursor", *cursor)
	}
	return "/orders?" + q.Encode()
}

func (v *ordersView) add(side string, row orderRow) {
	switch side {
	case "buy":
		row.Side = "매수"
	case "sell":
		row.Side = "매도"
	default:
		side, row.Side = "unknown", "미확인"
	}
	if v.Side == "" || v.Side == side {
		v.Rows = append(v.Rows, row)
	}
}

func (v *ordersView) setPage(total *int, dataAsOf *time.Time, next *string) {
	v.Incomplete, v.DataAsOf = total == nil, orderTime(dataAsOf)
	if next != nil {
		v.Next = v.pageURL(next)
	}
}

func (s server) readLiveOrders(ctx context.Context, v *ordersView, q *autotrader.RetroDayParams) error {
	page, err := decodeOrderPage[autotrader.ChainRow](s.orderHistory.RetroDay(ctx, q))
	if err != nil {
		return err
	}
	v.setPage(page.Total, page.DataAsOf, page.NextCursor)
	allRows, complete, consistent := s.allLiveOrderRows(ctx, q, page)
	if !complete {
		v.Incomplete = true
	}
	var fills map[string]autotrader.ChainRow
	if complete && consistent {
		fills = linkedOrderFills(allRows)
	} else {
		v.Incomplete = true
	}
	decisions := s.linkedOrderDecisions(ctx, q, allRows)
	for _, event := range page.Data {
		row := orderRow{Symbol: event.Symbol, Price: orderValue(event.Price), Currency: orderValue(event.Currency)}
		switch event.Stage {
		case "order":
			row.Kind, row.State, row.OrderTime = "주문", orderState(event.Status), orderTime(event.EventAt)
			row.RequestedQty = orderValue(event.Quantity)
			var side string
			if fill := fills[event.EventRef]; fill.Symbol != "" && fill.Symbol == event.Symbol {
				side, row.FilledQty = fillSide(fill.Status), orderValue(fill.Quantity)
			}
			if decision := decisions[orderValue(event.DecisionRef)]; recorded(event.DecisionLinkBasis) && decision.Symbol == event.Symbol {
				row.Strategy = orderValue(decision.Strategy)
				if side == "" && decision.Side != nil {
					side = string(*decision.Side)
				}
			}
			v.add(side, row)
		case "fill":
			row.Kind, row.State, row.FilledQty = "체결", "체결 기록", orderValue(event.Quantity)
			if event.FillTimeBasis != nil && *event.FillTimeBasis == autotrader.ChainRowFillTimeBasisBrokerFillTime {
				row.BrokerFillTime = orderTime(event.EventAt)
			} else {
				row.EvidenceTime = orderTime(event.EventAt)
			}
			v.add(fillSide(event.Status), row)
		}
	}
	return nil
}

const orderHistoryMaxPages = 20

// allLiveOrderRows walks the bounded day chain so order rows on any page can
// join their recorded fills. The requested page remains the one rendered.
func sameSnapshot(a, b *time.Time) bool {
	return a != nil && b != nil && a.Equal(*b)
}

func (s server) allLiveOrderRows(ctx context.Context, q *autotrader.RetroDayParams, current orderPage[autotrader.ChainRow]) ([]autotrader.ChainRow, bool, bool) {
	first := current
	consistent := true
	if q.Cursor != nil {
		firstQuery := *q
		firstQuery.Cursor = nil
		var err error
		first, err = decodeOrderPage[autotrader.ChainRow](s.orderHistory.RetroDay(ctx, &firstQuery))
		if err != nil {
			return current.Data, false, false
		}
		consistent = sameSnapshot(current.DataAsOf, first.DataAsOf)
	}
	rows := append([]autotrader.ChainRow(nil), first.Data...)
	seen := map[string]bool{}
	next := first.NextCursor
	pageCount := 1
	for next != nil {
		cursor := *next
		if seen[cursor] {
			return rows, false, false
		}
		seen[cursor] = true
		pageQuery := *q
		pageQuery.Cursor = &cursor
		page, err := decodeOrderPage[autotrader.ChainRow](s.orderHistory.RetroDay(ctx, &pageQuery))
		if err != nil {
			return rows, false, false
		}
		if !sameSnapshot(first.DataAsOf, page.DataAsOf) {
			consistent = false
		}
		rows = append(rows, page.Data...)
		next = page.NextCursor
		pageCount++
	}
	if pageCount == 1 {
		consistent = true
	}
	return rows, next == nil, consistent
}

func recorded(basis *autotrader.LinkBasis) bool {
	return basis != nil && *basis == "recorded"
}

func linkedOrderFills(rows []autotrader.ChainRow) map[string]autotrader.ChainRow {
	type aggregate struct {
		row   autotrader.ChainRow
		total *big.Rat
		scale int
		valid bool
	}
	fills := map[string]*aggregate{}
	seenEvents := map[string]autotrader.ChainRow{}
	for _, row := range rows {
		ref := orderValue(row.LinkedRef)
		if row.Stage != "fill" || ref == "" || !recorded(row.LinkBasis) {
			continue
		}
		agg := fills[ref]
		if agg == nil {
			agg = &aggregate{row: row, total: new(big.Rat), valid: true}
			fills[ref] = agg
		}
		if row.EventRef == "" {
			agg.valid = false
			continue
		}
		if previous, exists := seenEvents[row.EventRef]; exists {
			previousRef := orderValue(previous.LinkedRef)
			if previous.Symbol != row.Symbol || previous.Status != row.Status || previousRef != ref || orderValue(previous.Quantity) != orderValue(row.Quantity) {
				agg.valid = false
				if previousAgg := fills[previousRef]; previousAgg != nil {
					previousAgg.valid = false
				}
			}
			continue
		}
		seenEvents[row.EventRef] = row
		value := orderValue(row.Quantity)
		rational, ok := new(big.Rat).SetString(value)
		if !ok {
			agg.valid = false
			continue
		}
		agg.total.Add(agg.total, rational)
		if point := strings.IndexByte(value, '.'); point >= 0 && len(value)-point-1 > agg.scale {
			agg.scale = len(value) - point - 1
		}
		if row.Symbol != agg.row.Symbol || row.Status != agg.row.Status {
			agg.valid = false
		}
	}
	out := make(map[string]autotrader.ChainRow, len(fills))
	for ref, agg := range fills {
		if !agg.valid {
			continue
		}
		quantity := decimalString(agg.total, agg.scale)
		agg.row.Quantity = &quantity
		out[ref] = agg.row
	}
	return out
}

func decimalString(value *big.Rat, scale int) string {
	formatted := value.FloatString(scale)
	if strings.Contains(formatted, ".") {
		formatted = strings.TrimRight(strings.TrimRight(formatted, "0"), ".")
	}
	return formatted
}

func (s server) linkedOrderDecisions(ctx context.Context, q *autotrader.RetroDayParams, rows []autotrader.ChainRow) map[string]autotrader.DecisionRow {
	refsBySymbol := map[string]map[string]bool{}
	for _, row := range rows {
		if row.Stage != "order" || !recorded(row.DecisionLinkBasis) || orderValue(row.DecisionRef) == "" {
			continue
		}
		if refsBySymbol[row.Symbol] == nil {
			refsBySymbol[row.Symbol] = map[string]bool{}
		}
		refsBySymbol[row.Symbol][orderValue(row.DecisionRef)] = true
	}
	if len(refsBySymbol) == 0 {
		return nil
	}
	market := autotrader.RetroDecisionsParamsMarket(q.Market)
	limit := 500
	byRef := make(map[string]autotrader.DecisionRow)
	for symbol, refs := range refsBySymbol {
		pending := make(map[string]bool, len(refs))
		for ref := range refs {
			pending[ref] = true
		}
		end := q.Date.Time
		oldest := end.AddDate(0, 0, -365)
		for !end.Before(oldest) && len(pending) > 0 {
			start := end.AddDate(0, 0, -29)
			if start.Before(oldest) {
				start = oldest
			}
			searchDecisionWindow(ctx, s.orderHistory, market, symbol, openapi_types.Date{Time: start}, openapi_types.Date{Time: end}, &limit, pending, byRef)
			end = start.AddDate(0, 0, -1)
		}
	}
	return byRef
}

const maxDecisionWindowRows = 5000

func searchDecisionWindow(ctx context.Context, source OrderHistorySource, market autotrader.RetroDecisionsParamsMarket, symbol string, from, to openapi_types.Date, limit *int, pending map[string]bool, found map[string]autotrader.DecisionRow) {
	if len(pending) == 0 {
		return
	}
	symbolFilter := symbol
	page, err := decodeOrderPage[autotrader.DecisionRow](source.RetroDecisions(ctx, &autotrader.RetroDecisionsParams{
		Market: &market, Symbol: &symbolFilter, From: from, To: to, Limit: limit,
	}))
	if err != nil {
		return
	}
	if page.Total != nil && *page.Total >= maxDecisionWindowRows && to.Time.Sub(from.Time) >= 24*time.Hour {
		middle := from.Time.AddDate(0, 0, int(to.Time.Sub(from.Time).Hours()/48))
		newerFrom := middle.AddDate(0, 0, 1)
		searchDecisionWindow(ctx, source, market, symbol, openapi_types.Date{Time: newerFrom}, to, limit, pending, found)
		searchDecisionWindow(ctx, source, market, symbol, from, openapi_types.Date{Time: middle}, limit, pending, found)
		return
	}
	for _, decision := range page.Data {
		if pending[decision.DecisionRef] {
			found[decision.DecisionRef] = decision
			delete(pending, decision.DecisionRef)
		}
	}
	cursor := page.NextCursor
	seen := map[string]bool{}
	for pageNo := 1; cursor != nil && pageNo < orderHistoryMaxPages && len(pending) > 0; pageNo++ {
		if seen[*cursor] {
			return
		}
		seen[*cursor] = true
		decisions, err := decodeOrderPage[autotrader.DecisionRow](source.RetroDecisions(ctx, &autotrader.RetroDecisionsParams{
			Market: &market, Symbol: &symbolFilter, From: from, To: to, Limit: limit, Cursor: cursor,
		}))
		if err != nil {
			return
		}
		for _, decision := range decisions.Data {
			if pending[decision.DecisionRef] {
				found[decision.DecisionRef] = decision
				delete(pending, decision.DecisionRef)
			}
		}
		cursor = decisions.NextCursor
	}
}

func (s server) readPaperOrders(ctx context.Context, v *ordersView, q *autotrader.ManualPaperOrdersParams, firstPage bool) error {
	firstQuery := *q
	firstQuery.Cursor = nil
	page, err := decodeOrderPage[autotrader.ManualPaperOrderRow](s.orderHistory.ManualPaperOrders(ctx, &firstQuery))
	if err != nil {
		return err
	}
	pages := []orderPage[autotrader.ManualPaperOrderRow]{page}
	cursors := []string{""}
	seen := map[string]bool{}
	next := page.NextCursor
	for next != nil {
		cursor := *next
		if seen[cursor] {
			break
		}
		seen[cursor] = true
		pageQuery := *q
		pageQuery.Cursor = &cursor
		following, err := decodeOrderPage[autotrader.ManualPaperOrderRow](s.orderHistory.ManualPaperOrders(ctx, &pageQuery))
		if err != nil {
			return err
		}
		pages = append(pages, following)
		cursors = append(cursors, cursor)
		next = following.NextCursor
	}
	selected := len(pages) - 1
	if firstPage {
		selected = 0
	} else if q.Cursor != nil {
		selected = -1
		for i, cursor := range cursors {
			if cursor == *q.Cursor {
				selected = i
				break
			}
		}
		if selected < 0 {
			return errors.New("paper order cursor was not found in the bounded history")
		}
	}
	page = pages[selected]
	v.setPage(page.Total, page.DataAsOf, nil)
	if next != nil {
		v.Incomplete = true
	}
	// Paper pages run oldest (0) to newest (L): First links to the newest page,
	// Next to the previous page, and Oldest to page 0.
	v.First, v.Next, v.Oldest = "", "", ""
	if selected < len(pages)-1 {
		v.First = v.pageURL(nil)
	}
	if selected > 0 {
		if selected == 1 {
			v.Next = v.pageURL(nil) + "&paper_page=first"
		} else {
			previous := cursors[selected-1]
			v.Next = v.pageURL(&previous)
		}
	}
	if selected > 1 {
		v.Oldest = v.pageURL(nil) + "&paper_page=first"
	}
	for i := len(page.Data) - 1; i >= 0; i-- {
		order := page.Data[i]
		if !order.BrokerOrderBound || order.Mode != "mock" {
			continue
		}
		v.add(string(order.Side), orderRow{
			Kind: "주문", Symbol: order.Symbol, State: paperOrderState(order), Currency: string(order.Currency),
			RequestedQty: paperRequestedSize(order), FilledQty: orderValue(order.FilledQuantity), Price: orderValue(order.AverageFillPrice),
			OrderTime: orderTime(order.SubmittedAt), BrokerFillTime: orderTime(order.BrokerFillTime),
		})
	}
	return nil
}

func paperRequestedSize(order autotrader.ManualPaperOrderRow) string {
	if order.RequestedQuantity != nil {
		return orderValue(order.RequestedQuantity)
	}
	if order.RequestedNotional != nil {
		return orderValue(order.RequestedNotional) + " " + string(order.Currency)
	}
	return ""
}

func paperOrderState(order autotrader.ManualPaperOrderRow) string {
	switch order.LifecycleState {
	case "submitted":
		filled, filledOK := new(big.Rat).SetString(orderValue(order.FilledQuantity))
		if filledOK && filled.Sign() > 0 {
			requested, requestedOK := new(big.Rat).SetString(orderValue(order.RequestedQuantity))
			if requestedOK && filled.Cmp(requested) < 0 {
				return "부분 체결"
			}
			return "접수 · 체결 수량 기록"
		}
		return "접수"
	case "position_reconciled", "final_reconciled":
		return "대사 완료"
	case "closed":
		return "종료"
	case "anomaly":
		return "확인 필요"
	default:
		return orderState(string(order.LifecycleState))
	}
}

func fillSide(status string) string {
	switch status {
	case "buy_filled":
		return "buy"
	case "sell_filled":
		return "sell"
	default:
		return ""
	}
}

func orderState(status string) string {
	switch status {
	case "working":
		return "미체결 · 주문 중"
	case "filled":
		return "전량 체결"
	case "partially_filled":
		return "부분 체결"
	case "cancelled", "canceled":
		return "취소"
	case "expired":
		return "만료"
	case "rejected":
		return "거절"
	default:
		return "상태 미확인"
	}
}

func orderTime(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return priceTime(*t)
}

func orderValue(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
