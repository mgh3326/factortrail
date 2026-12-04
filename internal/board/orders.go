package board

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/url"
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
	Mode, Market, Venue, Side, Day string
	Notice, DataAsOf, First, Next  string
	Incomplete                     bool
	Rows                           []orderRow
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
		err = s.readPaperOrders(ctx, &v, &autotrader.ManualPaperOrdersParams{Venue: &venue, Limit: &limit, Cursor: cursor})
	}
	status := http.StatusOK
	if err != nil {
		v.Notice = "원장 조회 실패 · 주문과 체결을 확인할 수 없습니다."
		status = http.StatusBadGateway
	}
	s.render(w, r, "orders", v, status)
}

func (v ordersView) pageURL(cursor *string) string {
	q := url.Values{"mode": {v.Mode}, "side": {v.Side}}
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
	fills := linkedOrderFills(page.Data)
	decisions := s.linkedOrderDecisions(ctx, q, page.Data)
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

func recorded(basis *autotrader.LinkBasis) bool {
	return basis != nil && *basis == "recorded"
}

func linkedOrderFills(rows []autotrader.ChainRow) map[string]autotrader.ChainRow {
	fills := map[string]autotrader.ChainRow{}
	for _, row := range rows {
		ref := orderValue(row.LinkedRef)
		if row.Stage != "fill" || ref == "" || !recorded(row.LinkBasis) {
			continue
		}
		if _, exists := fills[ref]; exists {
			// Only a unique aggregate supplies an order's filled quantity.
			fills[ref] = autotrader.ChainRow{}
			continue
		}
		fills[ref] = row
	}
	return fills
}

func (s server) linkedOrderDecisions(ctx context.Context, q *autotrader.RetroDayParams, rows []autotrader.ChainRow) map[string]autotrader.DecisionRow {
	for _, row := range rows {
		if row.Stage != "order" || !recorded(row.DecisionLinkBasis) || orderValue(row.DecisionRef) == "" {
			continue
		}
		market := autotrader.RetroDecisionsParamsMarket(q.Market)
		decisions, err := decodeOrderPage[autotrader.DecisionRow](s.orderHistory.RetroDecisions(ctx, &autotrader.RetroDecisionsParams{
			Market: &market, From: q.Date, To: q.Date, Limit: q.Limit,
		}))
		if err != nil {
			return nil
		}
		byRef := make(map[string]autotrader.DecisionRow, len(decisions.Data))
		for _, decision := range decisions.Data {
			byRef[decision.DecisionRef] = decision
		}
		return byRef
	}
	return nil
}

func (s server) readPaperOrders(ctx context.Context, v *ordersView, q *autotrader.ManualPaperOrdersParams) error {
	page, err := decodeOrderPage[autotrader.ManualPaperOrderRow](s.orderHistory.ManualPaperOrders(ctx, q))
	if err != nil {
		return err
	}
	v.setPage(page.Total, page.DataAsOf, page.NextCursor)
	for _, order := range page.Data {
		if !order.BrokerOrderBound || order.Mode != "mock" {
			continue
		}
		v.add(string(order.Side), orderRow{
			Kind: "주문", Symbol: order.Symbol, State: paperOrderState(order), Currency: string(order.Currency),
			RequestedQty: orderValue(order.RequestedQuantity), FilledQty: orderValue(order.FilledQuantity), Price: orderValue(order.AverageFillPrice),
			OrderTime: orderTime(order.SubmittedAt), BrokerFillTime: orderTime(order.BrokerFillTime),
		})
	}
	return nil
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
