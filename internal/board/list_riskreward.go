package board

import (
	"crypto/sha256"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/riskreward"
)

type rrListFilter struct {
	RRMin, RRSort string
}

var rrMinimums = []string{"1", "1.5", "2", "3"}

func (rrListFilter) RRMinimums() []string { return rrMinimums }

func listRRFilter(q url.Values) (rrListFilter, bool) {
	f := rrListFilter{RRMin: q.Get("rr_min"), RRSort: q.Get("rr_sort")}
	return f, (f.RRMin == "" || slices.Contains(rrMinimums, f.RRMin)) &&
		(f.RRSort == "" || f.RRSort == "desc" || f.RRSort == "asc")
}

type rrListBudget struct {
	Account, Currency, Percent, Preference, Reason string
	Submitted, ValidPercent                        bool
}

var rrCurrencies = []string{"KRW", "USD", "USDT", "BTC", "USDC", "FDUSD", "ETH", "BNB", "EUR", "TRY"}

func (rrListBudget) Currencies() []string { return rrCurrencies }

func readListBudget(w http.ResponseWriter, r *http.Request) (rrListBudget, bool) {
	b := rrListBudget{Percent: "1"}
	w.Header().Set("Referrer-Policy", "same-origin")
	if id, ok := auth.IdentityFrom(r.Context()); ok && id.Email != "" {
		b.Preference = fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ToLower(id.Email))))
	}
	if r.Method != http.MethodPost {
		return b, true
	}
	if !sameOrigin(r) {
		http.NotFound(w, r)
		return b, false
	}
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, maxPositionForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return b, false
	}
	b.Submitted = true
	b.Account = strings.TrimSpace(r.PostForm.Get("rr_account"))
	b.Currency = r.PostForm.Get("rr_currency")
	b.Percent = strings.TrimSpace(r.PostForm.Get("rr_percent"))
	if b.Percent == "" {
		b.Percent = "1"
	}
	b.ValidPercent = len(b.Percent) <= 80 && riskreward.ValidPercent(b.Percent)
	switch {
	case !b.ValidPercent:
		b.Reason = rrReasonText[riskreward.InvalidPercent]
	case b.Account != "":
		if _, ok := riskreward.PositiveDecimal(b.Account); len(b.Account) > 80 || !ok {
			b.Reason = rrReasonText[riskreward.InvalidAccount]
		} else if !slices.Contains(rrCurrencies, b.Currency) {
			b.Reason = "계좌 통화를 고르세요."
		}
	}
	return b, true
}

type rrListRow struct {
	Levels                                                      rrLevels
	Market, Currency, Basis, Ratio, BreakEven, Reason, Quantity string
	ratio                                                       *big.Rat
	prices                                                      riskreward.Prices
}

func newRRListRow(market, basis string, levels rrLevels) rrListRow {
	return newRRListRowPrices(market, basis, levels, riskreward.Prices{})
}

func newRRListRowPrices(market, basis string, levels rrLevels, prices riskreward.Prices) rrListRow {
	row := rrListRow{Market: market, Basis: basis, Levels: levels, prices: prices}
	switch market {
	case "kr":
		row.Currency = "KRW"
	case "us":
		row.Currency = "USD"
	case "binance":
		// Both scan lists currently use Binance's USDT pairs.
		row.Currency = "USDT"
	}
	out, reason := riskreward.CalculatePrices(row.input(), prices)
	if reason != "" {
		row.Reason = rrReasonText[reason]
		if reason == riskreward.InvalidTarget && levels.Target == "" {
			row.Reason = "1차 목표가를 확인할 수 없습니다."
		}
		return row
	}
	target := out.Targets[0]
	row.ratio = target.NetRatio
	row.Ratio = rrRounded(target.NetRatio)
	row.BreakEven = rrRounded(new(big.Rat).Mul(target.BreakEven, big.NewRat(100, 1))) + "%"
	return row
}

func (row rrListRow) input() riskreward.Input {
	return riskreward.Input{Market: row.Market, Side: row.Levels.Side, Entry: row.Levels.Entry,
		Stop: row.Levels.Stop, Targets: []string{row.Levels.Target}}
}

// CurrencyNotice is the existing notice for a quote the account currency list
// does not offer; such a row can never be sized from this form.
func (row rrListRow) CurrencyNotice() string {
	if row.Currency != "" && !slices.Contains(rrCurrencies, row.Currency) {
		return "계좌 통화를 고르세요."
	}
	return ""
}

func (row *rrListRow) size(b rrListBudget) {
	if row.ratio == nil || b.Account == "" || b.Currency == "" || b.Currency != row.Currency || b.Reason != "" {
		return
	}
	in := row.input()
	in.Account, in.RiskPercent = b.Account, b.Percent
	out, reason := riskreward.CalculatePrices(in, row.prices)
	if reason == "" {
		row.Quantity = exactDecimal(out.Quantity)
	}
}

func selectRRRows[T any](rows []T, filter rrListFilter, rr func(*T) *rrListRow) []T {
	if min, ok := riskreward.PositiveDecimal(filter.RRMin); ok {
		rows = slices.DeleteFunc(rows, func(row T) bool {
			ratio := rr(&row).ratio
			return ratio == nil || ratio.Cmp(min) < 0
		})
	}
	if filter.RRSort != "" {
		slices.SortStableFunc(rows, func(a, b T) int {
			x, y := rr(&a).ratio, rr(&b).ratio
			switch {
			case x == nil && y == nil:
				return 0
			case x == nil:
				return 1
			case y == nil:
				return -1
			case filter.RRSort == "asc":
				return x.Cmp(y)
			default:
				return y.Cmp(x)
			}
		})
	}
	return rows
}

func rrChartLink(market, symbol, tf string, levels rrLevels, prices riskreward.Prices) string {
	q := url.Values{
		"market": {market}, "symbol": {symbol}, "tf": {tf},
		"rr_side": {levels.Side}, "rr_entry": {levels.Entry}, "rr_stop": {levels.Stop},
		"rr_target": {levels.Target}, "rr_target2": {levels.Target2},
	}
	setExact := func(key string, price *big.Rat) {
		if price == nil {
			return
		}
		if _, exact := price.FloatPrec(); exact {
			return
		}
		q.Set(key, price.Num().String()+"/"+price.Denom().String())
	}
	setExact("rr_entry_exact", prices.Entry)
	setExact("rr_stop_exact", prices.Stop)
	if len(prices.Targets) > 0 {
		setExact("rr_target_exact", prices.Targets[0])
	}
	return "/symbol/chart?" + q.Encode() + "#risk-reward"
}
