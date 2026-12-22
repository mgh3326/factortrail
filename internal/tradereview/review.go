package tradereview

import (
	"cmp"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Report is the whole review: what the page shows and what the JSON holds.
type Report struct {
	Currency  string     `json:"currency"`
	Orders    []Order    `json:"orders"`
	Positions []Position `json:"positions"`
	// HasPlan turns the planned-price columns on.
	HasPlan bool `json:"-"`
}

// Order is every row of one order, grouped.
type Order struct {
	Ref          string  `json:"ref"`
	Account      string  `json:"account"`
	Date         string  `json:"date"`
	Time         string  `json:"time"`
	Symbol       string  `json:"symbol"`
	Name         string  `json:"name"`
	Side         string  `json:"side"`
	Status       string  `json:"status"`
	OrderedQty   int64   `json:"ordered_qty"`
	FilledQty    int64   `json:"filled_qty"`
	UnfilledQty  int64   `json:"unfilled_qty"`
	AvgFillPrice *Amount `json:"avg_fill_price"`
	Fee          Amount  `json:"fee"`
	Tax          Amount  `json:"tax"`
	// RealizedPnL is set for a filled sell whose cost is known.
	RealizedPnL *Amount `json:"realized_pnl"`
	CostUnknown bool    `json:"cost_unknown,omitempty"`
	Plan        *Plan   `json:"plan,omitempty"`
}

// Plan is present only on an order the plan file names.
type Plan struct {
	PlannedPrice     Amount  `json:"planned_price"`
	FillMinusPlanned *Amount `json:"fill_minus_planned,omitempty"`
	UnfilledReason   string  `json:"unfilled_reason,omitempty"`
}

// Position is what the file leaves open in one account and symbol.
type Position struct {
	Account  string `json:"account"`
	Symbol   string `json:"symbol"`
	Name     string `json:"name"`
	Quantity int64  `json:"quantity"`
	// AvgCost includes buy fees and taxes. Nil when the cost is unknown.
	AvgCost       *Amount `json:"avg_cost"`
	CostUnknown   bool    `json:"cost_unknown,omitempty"`
	Price         *Amount `json:"price,omitempty"`
	PriceSource   string  `json:"price_source,omitempty"`
	PriceDate     string  `json:"price_date,omitempty"`
	UnrealizedPnL *Amount `json:"unrealized_pnl"`
}

type orderGroup struct {
	first        tradeRow // the earliest row
	rows         []tradeRow
	filled       int64
	gross        *big.Rat // sum of fill price times fill quantity
	fee, tax     *big.Rat
	realized     *big.Rat
	costUnknown  bool
	accountIndex int
}

type holdingKey struct{ account, symbol string }

// holding follows one position by the moving-average method.
type holding struct {
	name string
	qty  int64
	cost *big.Rat
	// unknown is set once the file sells more than it bought: shares from
	// before the file exist, and their cost would move every later average.
	unknown bool
}

// chronological orders rows by time. Rows of the same second keep file order.
func chronological(a, b tradeRow) int {
	return cmp.Or(cmp.Compare(a.key.date, b.key.date), cmp.Compare(a.time, b.time), cmp.Compare(a.line, b.line))
}

func build(rows []tradeRow, plans []plan, quotes []quote) (*Report, error) {
	if err := screen(rows, plans, quotes); err != nil {
		return nil, err
	}
	rows = slices.Clone(rows)
	slices.SortFunc(rows, chronological)

	groups := map[orderKey]*orderGroup{}
	var ordered []*orderGroup
	holdings := map[holdingKey]*holding{}
	accounts := map[string]int{}
	for _, row := range rows {
		g := groups[row.key]
		if g == nil {
			if accounts[row.key.account] == 0 {
				accounts[row.key.account] = len(accounts) + 1
			}
			g = &orderGroup{first: row, gross: new(big.Rat), fee: new(big.Rat), tax: new(big.Rat), realized: new(big.Rat), accountIndex: accounts[row.key.account]}
			groups[row.key] = g
			ordered = append(ordered, g)
		}
		if row.symbol != g.first.symbol || row.name != g.first.name || row.side != g.first.side || row.orderQty != g.first.orderQty {
			return nil, fmt.Errorf("trades line %d: symbol, name, side or order_qty differs from line %d of the same order", row.line, g.first.line)
		}
		g.rows = append(g.rows, row)
		if row.fillQty == 0 {
			continue
		}
		if row.fillQty > g.first.orderQty-g.filled {
			return nil, fmt.Errorf("trades line %d: fills add up to more than order_qty", row.line)
		}
		g.filled += row.fillQty
		value := times(row.price, row.fillQty)
		g.gross.Add(g.gross, value)
		g.fee.Add(g.fee, row.fee)
		g.tax.Add(g.tax, row.tax)

		key := holdingKey{row.key.account, row.symbol}
		h := holdings[key]
		if h == nil {
			h = &holding{cost: new(big.Rat)}
			holdings[key] = h
		}
		h.name = row.name
		costs := new(big.Rat).Add(row.fee, row.tax)
		switch {
		case row.side == sideBuy:
			h.qty += row.fillQty
			h.cost.Add(h.cost, value).Add(h.cost, costs)
		case !h.unknown && row.fillQty <= h.qty:
			sold := new(big.Rat).Mul(h.cost, big.NewRat(row.fillQty, h.qty))
			g.realized.Add(g.realized, value).Sub(g.realized, costs).Sub(g.realized, sold)
			h.cost.Sub(h.cost, sold)
			h.qty -= row.fillQty
		default:
			h.unknown, g.costUnknown = true, true
			h.qty = max(h.qty-row.fillQty, 0)
		}
	}

	report := &Report{Currency: "KRW", Orders: []Order{}, Positions: []Position{}}
	for i, g := range ordered {
		report.Orders = append(report.Orders, g.order(fmt.Sprintf("O%d", i+1)))
	}
	if err := attachPlans(report, ordered, groups, plans); err != nil {
		return nil, err
	}
	if err := attachPositions(report, holdings, accounts, quotes); err != nil {
		return nil, err
	}
	return report, nil
}

func (g *orderGroup) order(ref string) Order {
	o := Order{
		Ref:         ref,
		Account:     accountRef(g.accountIndex),
		Date:        g.first.key.date,
		Time:        g.first.time,
		Symbol:      g.first.symbol,
		Name:        g.first.name,
		Side:        g.first.side,
		OrderedQty:  g.first.orderQty,
		FilledQty:   g.filled,
		UnfilledQty: g.first.orderQty - g.filled,
		Fee:         Amount{g.fee},
		Tax:         Amount{g.tax},
		CostUnknown: g.costUnknown,
	}
	switch {
	case g.filled == 0:
		o.Status = "unfilled"
	case o.UnfilledQty > 0:
		o.Status = "partial"
	default:
		o.Status = "filled"
	}
	if g.filled > 0 {
		o.AvgFillPrice = &Amount{new(big.Rat).Quo(g.gross, big.NewRat(g.filled, 1))}
		if g.first.side == sideSell && !g.costUnknown {
			o.RealizedPnL = &Amount{g.realized}
		}
	}
	return o
}

func attachPlans(report *Report, ordered []*orderGroup, groups map[orderKey]*orderGroup, plans []plan) error {
	index := make(map[*orderGroup]int, len(ordered))
	for i, g := range ordered {
		index[g] = i
	}
	for _, p := range plans {
		g := groups[p.key]
		if g == nil {
			return fmt.Errorf("plan line %d: no order in the trades file has this account, date and order_id", p.line)
		}
		o := &report.Orders[index[g]]
		if o.Plan != nil {
			return fmt.Errorf("plan line %d: this order already has a plan", p.line)
		}
		if p.reason != "" && o.UnfilledQty == 0 {
			return fmt.Errorf("plan line %d: unfilled_reason is set but the order is fully filled", p.line)
		}
		o.Plan = &Plan{PlannedPrice: Amount{p.price}, UnfilledReason: p.reason}
		if o.AvgFillPrice != nil {
			o.Plan.FillMinusPlanned = &Amount{new(big.Rat).Sub(o.AvgFillPrice.r, p.price)}
		}
		report.HasPlan = true
	}
	return nil
}

func attachPositions(report *Report, holdings map[holdingKey]*holding, accounts map[string]int, quotes []quote) error {
	priced := map[string]quote{}
	for _, q := range quotes {
		if _, ok := priced[q.symbol]; ok {
			return fmt.Errorf("prices line %d: this symbol already has a price", q.line)
		}
		priced[q.symbol] = q
	}
	keys := make([]holdingKey, 0, len(holdings))
	for key, h := range holdings {
		if h.qty > 0 {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b holdingKey) int {
		return cmp.Or(cmp.Compare(accounts[a.account], accounts[b.account]), cmp.Compare(a.symbol, b.symbol))
	})
	for _, key := range keys {
		h := holdings[key]
		p := Position{Account: accountRef(accounts[key.account]), Symbol: key.symbol, Name: h.name, Quantity: h.qty, CostUnknown: h.unknown}
		if !h.unknown {
			p.AvgCost = &Amount{new(big.Rat).Quo(h.cost, big.NewRat(h.qty, 1))}
		}
		if q, ok := priced[key.symbol]; ok {
			p.Price, p.PriceSource, p.PriceDate = &Amount{q.price}, q.source, q.date
			if !h.unknown {
				p.UnrealizedPnL = &Amount{new(big.Rat).Sub(times(q.price, h.qty), h.cost)}
			}
		}
		report.Positions = append(report.Positions, p)
	}
	return nil
}

func accountRef(i int) string { return fmt.Sprintf("A%d", i) }

func times(price *big.Rat, qty int64) *big.Rat {
	return new(big.Rat).Mul(price, big.NewRat(qty, 1))
}

// screen refuses an account number or order ID that was typed into a column the
// report copies out.
func screen(rows []tradeRow, plans []plan, quotes []quote) error {
	var ids, accounts []string
	for _, row := range rows {
		accounts = append(accounts, normalizeID(row.key.account))
		ids = append(ids, normalizeID(row.key.account), normalizeID(row.key.orderID))
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	slices.Sort(accounts)
	accounts = slices.Compact(accounts)

	refuse := func(file string, line int, column string) error {
		return fmt.Errorf("%s line %d: column %s holds an account number or order ID; remove it", file, line, column)
	}
	for _, row := range rows {
		// A symbol is a short code, so only an exact match counts.
		if slices.Contains(ids, normalizeID(row.symbol)) {
			return refuse("trades", row.line, "symbol")
		}
		if mentions(row.name, withoutLatinNumbers(row.name), ids, accounts) {
			return refuse("trades", row.line, "name")
		}
	}
	for _, p := range plans {
		if mentions(p.reason, p.reason, ids, accounts) {
			return refuse("plan", p.line, "unfilled_reason")
		}
	}
	for _, q := range quotes {
		if mentions(q.source, withoutDates(q.source), ids, accounts) {
			return refuse("prices", q.line, "source")
		}
	}
	return nil
}

// mentions reports whether text holds one of the identifiers whatever the
// separators, or a long piece of an account number. The numbers of bare are also
// compared with the identifiers without their leading zeros; the caller leaves
// out of bare the digits that are part of something else.
func mentions(text, bare string, ids, accounts []string) bool {
	flat := normalizeID(text)
	bareNumbers := numbersIn(bare)
	for _, id := range ids {
		if strings.Contains(flat, id) {
			return true
		}
		short := strings.TrimLeft(id, "0")
		if len(short) >= minIDLen && slices.ContainsFunc(bareNumbers, func(n string) bool { return strings.TrimLeft(n, "0") == short }) {
			return true
		}
	}
	return slices.ContainsFunc(numbersIn(text), func(n string) bool {
		return len(n) >= accountPartLen && slices.ContainsFunc(accounts, func(a string) bool { return strings.Contains(a, n) })
	})
}

// numbersIn returns the numbers of text, read both as written and with grouping
// marks removed.
func numbersIn(text string) []string {
	folded := strings.Map(foldDigit, text)
	joined := strings.NewReplacer("-", "", ",", "", ".", "", " ", "").Replace(folded)
	notDigit := func(r rune) bool { return r < '0' || r > '9' }
	return append(strings.FieldsFunc(folded, notDigit), strings.FieldsFunc(joined, notDigit)...)
}

// latinNumber finds a number written straight after a Latin letter.
var latinNumber = regexp.MustCompile(`[A-Za-z][0-9]+`)

// withoutLatinNumbers replaces each such number, as in the product name TDF2050,
// by a mark that no number is read across. What follows the number is not looked
// at.
func withoutLatinNumbers(text string) string {
	return latinNumber.ReplaceAllLiteralString(strings.Map(foldDigit, text), "|")
}

// datePattern finds YYYY-MM-DD, YYYY.MM.DD and YYYY/MM/DD.
var datePattern = regexp.MustCompile(`[0-9]{4}(-[0-9]{2}-|\.[0-9]{2}\.|/[0-9]{2}/)[0-9]{2}`)

// withoutDates replaces each full calendar date, a real day with no digit on
// either side, by a mark that no number is read across.
func withoutDates(text string) string {
	folded := strings.Map(foldDigit, text)
	digitAt := func(i int) bool { return i >= 0 && i < len(folded) && folded[i] >= '0' && folded[i] <= '9' }
	var out strings.Builder
	end := 0
	for from := 0; ; {
		m := datePattern.FindStringIndex(folded[from:])
		if m == nil {
			break
		}
		start, stop := from+m[0], from+m[1]
		d := folded[start:stop]
		if _, err := time.Parse(time.DateOnly, d[:4]+"-"+d[5:7]+"-"+d[8:]); err != nil || digitAt(start-1) || digitAt(stop) {
			// A real date can start inside a run that is not one.
			from = start + 1
			continue
		}
		out.WriteString(folded[end:start])
		out.WriteByte('|')
		from, end = stop, stop
	}
	out.WriteString(folded[end:])
	return out.String()
}

// foldDigit turns a full-width digit into its ASCII form.
func foldDigit(r rune) rune {
	if r >= '０' && r <= '９' {
		return r - '０' + '0'
	}
	return r
}

// normalizeID keeps letters and digits, so 123-45 and 12345 compare equal.
func normalizeID(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToUpper(foldDigit(r))
		}
		return -1
	}, s)
}
