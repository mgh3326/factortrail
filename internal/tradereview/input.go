// Package tradereview builds an offline, one-page review of a trade history.
//
// It reads each input once, keeps nothing, and calls no service. Account numbers
// and order IDs are used only to group rows: the report carries ordinal refs.
// Errors name a file, line and column but never a cell value, so an identifier
// cannot leak through a message either.
//
// The input format is synthetic. No real broker export header was available, so
// there is no broker adapter.
package tradereview

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	tradesHeader = "account,order_id,date,time,symbol,name,side,order_qty,fill_qty,fill_price,fee,tax"
	plansHeader  = "account,date,order_id,planned_price,unfilled_reason"
	pricesHeader = "symbol,price,source,date"

	sideBuy  = "buy"
	sideSell = "sell"

	// minIDLen keeps identifiers long enough to be searched for in free text.
	minIDLen = 4
	// accountPartLen is the shortest piece of an account number that is refused
	// on its own: Korean 8+2 numbers are often written without the last two.
	accountPartLen = 8
)

var (
	decimalPattern = regexp.MustCompile(`^[0-9]{1,15}(\.[0-9]{1,2})?$`)
	qtyPattern     = regexp.MustCompile(`^[0-9]{1,12}$`)
	symbolPattern  = regexp.MustCompile(`^[A-Z0-9][A-Z0-9.-]{0,11}$`)
)

// orderKey identifies one order. Brokers restart order numbers every day, so the
// date is part of the key.
type orderKey struct{ account, date, orderID string }

// tradeRow is one row of the trades file: one fill, or no fill at all.
type tradeRow struct {
	line              int
	key               orderKey
	time              string
	symbol, name      string
	side              string
	orderQty, fillQty int64
	price, fee, tax   *big.Rat
}

type plan struct {
	line   int
	key    orderKey
	price  *big.Rat
	reason string
}

type quote struct {
	line         int
	symbol       string
	price        *big.Rat
	source, date string
}

// record is one CSV data row with the first problem found in its cells.
type record struct {
	file  string
	line  int
	cells map[string]string
	err   error
}

func (r *record) fail(column, want string) {
	if r.err == nil {
		r.err = fmt.Errorf("%s line %d: column %s %s", r.file, r.line, column, want)
	}
}

func (r *record) text(column string) string {
	v := r.cells[column]
	if v == "" {
		r.fail(column, "is empty")
	}
	return v
}

func (r *record) id(column string) string {
	v := r.cells[column]
	if len([]rune(normalizeID(v))) < minIDLen {
		r.fail(column, fmt.Sprintf("needs at least %d letters or digits", minIDLen))
	}
	return v
}

func (r *record) clock(column, layout string) string {
	v := r.cells[column]
	// time.Parse also takes 9:00:00 and 09:00:00.5; the round trip refuses both,
	// because rows are ordered by comparing these strings.
	if t, err := time.Parse(layout, v); err != nil || t.Format(layout) != v {
		r.fail(column, "must look like "+layout)
	}
	return v
}

func (r *record) symbol(column string) string {
	v := r.cells[column]
	if !symbolPattern.MatchString(v) {
		r.fail(column, "must be a symbol code such as 005930")
	}
	return v
}

func (r *record) qty(column string) int64 {
	v := r.cells[column]
	if !qtyPattern.MatchString(v) {
		r.fail(column, "must be a whole number")
		return 0
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	return n
}

// decimal reads a non-negative decimal. An empty cell is zero.
func (r *record) decimal(column string) *big.Rat {
	v := r.cells[column]
	n := new(big.Rat)
	if v == "" {
		return n
	}
	if !decimalPattern.MatchString(v) {
		r.fail(column, "must be a plain number with at most two decimals and no separators")
		return n
	}
	n.SetString(v)
	return n
}

func (r *record) positive(column string) *big.Rat {
	n := r.decimal(column)
	if n.Sign() <= 0 {
		r.fail(column, "must be above zero")
	}
	return n
}

// readCSV reads a file with exactly the given header.
func readCSV(file string, in io.Reader, header string) ([]*record, error) {
	data, err := io.ReadAll(in)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	// Korean spreadsheets often save CP949, which would garble names.
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("%s: not UTF-8 text; save the file as UTF-8", file)
	}
	reader := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
	columns := strings.Split(header, ",")
	var records []*record
	for first := true; ; first = false {
		row, err := reader.Read()
		if err != nil && err != io.EOF {
			var parse *csv.ParseError
			if errors.As(err, &parse) {
				return nil, fmt.Errorf("%s line %d: %w", file, parse.Line, parse.Err)
			}
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if first {
			if !slices.Equal(row, columns) {
				return nil, fmt.Errorf("%s: unsupported format, the first line must be %s", file, header)
			}
			continue
		}
		if err == io.EOF {
			return records, nil
		}
		// The reader skips blank lines, so ask it where the row really is.
		line, _ := reader.FieldPos(0)
		r := &record{file: file, line: line, cells: make(map[string]string, len(columns))}
		for j, column := range columns {
			r.cells[column] = strings.TrimSpace(row[j])
		}
		records = append(records, r)
	}
}

func readTrades(in io.Reader) ([]tradeRow, error) {
	records, err := readCSV("trades", in, tradesHeader)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, errors.New("trades: no rows")
	}
	rows := make([]tradeRow, 0, len(records))
	for _, r := range records {
		row := tradeRow{
			line:     r.line,
			key:      orderKey{account: r.id("account"), date: r.clock("date", time.DateOnly), orderID: r.id("order_id")},
			time:     r.clock("time", time.TimeOnly),
			symbol:   r.symbol("symbol"),
			name:     r.text("name"),
			side:     r.cells["side"],
			orderQty: r.qty("order_qty"),
			fillQty:  r.qty("fill_qty"),
			fee:      r.decimal("fee"),
			tax:      r.decimal("tax"),
		}
		if row.side != sideBuy && row.side != sideSell {
			r.fail("side", "must be buy or sell")
		}
		if row.orderQty == 0 {
			r.fail("order_qty", "must be above zero")
		}
		if row.fillQty > 0 {
			row.price = r.positive("fill_price")
		} else if r.cells["fill_price"] != "" || row.fee.Sign() != 0 || row.tax.Sign() != 0 {
			r.fail("fill_qty", "is zero, so fill_price must be empty and fee and tax zero")
		}
		if r.err != nil {
			return nil, r.err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func readPlans(in io.Reader) ([]plan, error) {
	if in == nil {
		return nil, nil
	}
	records, err := readCSV("plan", in, plansHeader)
	if err != nil {
		return nil, err
	}
	plans := make([]plan, 0, len(records))
	for _, r := range records {
		p := plan{
			line:   r.line,
			key:    orderKey{account: r.id("account"), date: r.clock("date", time.DateOnly), orderID: r.id("order_id")},
			price:  r.positive("planned_price"),
			reason: r.cells["unfilled_reason"],
		}
		if r.err != nil {
			return nil, r.err
		}
		plans = append(plans, p)
	}
	return plans, nil
}

func readPrices(in io.Reader) ([]quote, error) {
	if in == nil {
		return nil, nil
	}
	records, err := readCSV("prices", in, pricesHeader)
	if err != nil {
		return nil, err
	}
	quotes := make([]quote, 0, len(records))
	for _, r := range records {
		q := quote{
			line:   r.line,
			symbol: r.symbol("symbol"),
			price:  r.positive("price"),
			source: r.text("source"),
			date:   r.clock("date", time.DateOnly),
		}
		if r.err != nil {
			return nil, r.err
		}
		quotes = append(quotes, q)
	}
	return quotes, nil
}
