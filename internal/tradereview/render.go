package tradereview

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"html/template"
	"io"
	"math/big"
	"strings"
)

//go:embed page.html
var pageSource string

var page = template.Must(template.New("page").Funcs(template.FuncMap{
	"side": func(s string) string { return map[string]string{sideBuy: "매수", sideSell: "매도"}[s] },
	"status": func(s string) string {
		return map[string]string{"filled": "체결", "partial": "부분 체결", "unfilled": "미체결"}[s]
	},
}).Parse(pageSource))

// Amount is an exact number, written with at most two decimals.
type Amount struct{ r *big.Rat }

func (a Amount) plain() string {
	s := a.r.FloatString(2)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "-0" {
		return "0"
	}
	return s
}

// MarshalJSON writes the amount as a JSON number.
func (a Amount) MarshalJSON() ([]byte, error) { return []byte(a.plain()), nil }

// String is the page form, with thousands separators.
func (a Amount) String() string {
	whole, fraction, found := strings.Cut(a.plain(), ".")
	sign := ""
	if rest, negative := strings.CutPrefix(whole, "-"); negative {
		sign, whole = "-", rest
	}
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	if found {
		whole += "." + fraction
	}
	return sign + whole
}

// Inputs are the files of one review. Plan and Prices may be nil.
type Inputs struct {
	Trades, Plan, Prices io.Reader
}

// Generate reads each input once and returns the page and its JSON. It writes
// nothing itself.
func Generate(in Inputs) (html, data []byte, err error) {
	rows, err := readTrades(in.Trades)
	if err != nil {
		return nil, nil, err
	}
	plans, err := readPlans(in.Plan)
	if err != nil {
		return nil, nil, err
	}
	quotes, err := readPrices(in.Prices)
	if err != nil {
		return nil, nil, err
	}
	report, err := build(rows, plans, quotes)
	if err != nil {
		return nil, nil, err
	}
	var out bytes.Buffer
	if err := page.Execute(&out, report); err != nil {
		return nil, nil, err
	}
	data, err = json.MarshalIndent(report, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	return out.Bytes(), append(data, '\n'), nil
}
