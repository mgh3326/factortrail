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
	Account, Percent, Preference, Reason string
	Submitted, ValidPercent              bool
}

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
		}
	}
	return b, true
}

type rrListRow struct {
	Levels                                            rrLevels
	Market, Basis, Ratio, BreakEven, Reason, Quantity string
	ratio                                             *big.Rat
}

func newRRListRow(market, basis string, levels rrLevels) rrListRow {
	row := rrListRow{Market: market, Basis: basis, Levels: levels}
	out, reason := riskreward.Calculate(row.input())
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

func (row *rrListRow) size(b rrListBudget) {
	if row.ratio == nil || b.Account == "" || b.Reason != "" {
		return
	}
	in := row.input()
	in.Account, in.RiskPercent = b.Account, b.Percent
	out, reason := riskreward.Calculate(in)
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

func rrChartLink(market, symbol, tf string, levels rrLevels) string {
	q := url.Values{
		"market": {market}, "symbol": {symbol}, "tf": {tf},
		"rr_side": {levels.Side}, "rr_entry": {levels.Entry}, "rr_stop": {levels.Stop},
		"rr_target": {levels.Target}, "rr_target2": {levels.Target2},
	}
	return "/symbol/chart?" + q.Encode() + "#risk-reward"
}
