package tradereview

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden files")

var fixtures = []string{"filled", "partial", "unfilled"}

// generate runs one fixture. Its plan and prices files are optional.
func generate(t *testing.T, name string, skip ...string) (html, data []byte) {
	t.Helper()
	open := func(file string) io.Reader {
		for _, s := range skip {
			if s == file {
				return nil
			}
		}
		content, err := os.ReadFile(filepath.Join("testdata", name, file))
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return bytes.NewReader(content)
	}
	html, data, err := Generate(Inputs{Trades: open("trades.csv"), Plan: open("plan.csv"), Prices: open("prices.csv")})
	if err != nil {
		t.Fatal(err)
	}
	return html, data
}

func TestGolden(t *testing.T) {
	for _, name := range fixtures {
		t.Run(name, func(t *testing.T) {
			html, data := generate(t, name)
			for file, got := range map[string][]byte{"golden.html": html, "golden.json": data} {
				path := filepath.Join("testdata", name, file)
				if *update {
					if err := os.WriteFile(path, got, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				want, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s differs; got:\n%s", path, got)
				}
			}
		})
	}
}

// The expected numbers are worked out by hand, so a regenerated golden file
// cannot bless a wrong calculation.
func TestFixtureNumbers(t *testing.T) {
	want := map[string]string{
		// 4@70000 + 3@70100 + 3@70300 = 701,200, fees 100, cost per share 70,130.
		// Sell 2@71000 + 4@71500 = 428,000 - 60 - 771 - 6*70,130 = 6,389.
		// Open 4 shares at 72,000: 4*(72,000-70,130) = 7,480.
		"filled": `{"currency":"KRW","orders":[
			{"ref":"O1","account":"A1","date":"2026-12-01","time":"09:00:05","symbol":"005930","name":"삼성전자","side":"buy","status":"filled","ordered_qty":10,"filled_qty":10,"unfilled_qty":0,"avg_fill_price":70120,"fee":100,"tax":0,"realized_pnl":null},
			{"ref":"O2","account":"A1","date":"2026-12-02","time":"10:30:00","symbol":"005930","name":"삼성전자","side":"sell","status":"filled","ordered_qty":6,"filled_qty":6,"unfilled_qty":0,"avg_fill_price":71333.33,"fee":60,"tax":771,"realized_pnl":6389}],
			"positions":[{"account":"A1","symbol":"005930","name":"삼성전자","quantity":4,"avg_cost":70130,"price":72000,"price_source":"KRX 종가(합성)","price_date":"2026-12-04","unrealized_pnl":7480}]}`,
		// 4@200000 + 2@200600 = 1,201,200, fees 180, cost per share 200,230.
		// Sell 2@205000 = 410,000 - 61 - 738 - 400,460 = 8,741.
		// Open 4 shares at 199,000: 4*(199,000-200,230) = -4,920.
		"partial": `{"currency":"KRW","orders":[
			{"ref":"O1","account":"A1","date":"2026-12-01","time":"09:05:00","symbol":"000660","name":"SK하이닉스","side":"buy","status":"partial","ordered_qty":10,"filled_qty":6,"unfilled_qty":4,"avg_fill_price":200200,"fee":180,"tax":0,"realized_pnl":null,"plan":{"planned_price":200000,"fill_minus_planned":200,"unfilled_reason":"지정가 위로 가격 이탈"}},
			{"ref":"O2","account":"A1","date":"2026-12-02","time":"14:50:10","symbol":"000660","name":"SK하이닉스","side":"sell","status":"partial","ordered_qty":5,"filled_qty":2,"unfilled_qty":3,"avg_fill_price":205000,"fee":61,"tax":738,"realized_pnl":8741,"plan":{"planned_price":206000,"fill_minus_planned":-1000,"unfilled_reason":"장 마감 잔량 취소"}}],
			"positions":[{"account":"A1","symbol":"000660","name":"SK하이닉스","quantity":4,"avg_cost":200230,"price":199000,"price_source":"KRX 종가(합성)","price_date":"2026-12-04","unrealized_pnl":-4920}]}`,
		"unfilled": `{"currency":"KRW","orders":[
			{"ref":"O1","account":"A1","date":"2026-12-03","time":"09:00:00","symbol":"035420","name":"NAVER","side":"buy","status":"unfilled","ordered_qty":5,"filled_qty":0,"unfilled_qty":5,"avg_fill_price":null,"fee":0,"tax":0,"realized_pnl":null,"plan":{"planned_price":180000,"unfilled_reason":"지정가 미도달"}},
			{"ref":"O2","account":"A1","date":"2026-12-03","time":"09:01:00","symbol":"005380","name":"현대차","side":"sell","status":"unfilled","ordered_qty":3,"filled_qty":0,"unfilled_qty":3,"avg_fill_price":null,"fee":0,"tax":0,"realized_pnl":null}],
			"positions":[]}`,
	}
	for _, name := range fixtures {
		_, data := generate(t, name)
		if got, expected := compact(t, data), compact(t, []byte(want[name])); got != expected {
			t.Errorf("%s:\n got %s\nwant %s", name, got, expected)
		}
	}
}

func compact(t *testing.T, data []byte) string {
	t.Helper()
	var out bytes.Buffer
	if err := json.Compact(&out, data); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestPlanColumnsOnlyWithPlan(t *testing.T) {
	headers := []string{"계획가</th>", "체결가−계획가</th>", "미체결 사유</th>"}
	keys := []string{`"plan"`, `"planned_price"`, `"fill_minus_planned"`, `"unfilled_reason"`}

	html, data := generate(t, "partial")
	for _, s := range headers {
		if !strings.Contains(string(html), s) {
			t.Errorf("with a plan the page lacks %q", s)
		}
	}
	for _, s := range keys {
		if !strings.Contains(string(data), s) {
			t.Errorf("with a plan the JSON lacks %q", s)
		}
	}

	html, data = generate(t, "partial", "plan.csv")
	for _, s := range append(headers, "지정가 위로 가격 이탈", "206,000") {
		if strings.Contains(string(html), s) {
			t.Errorf("without a plan the page has %q", s)
		}
	}
	for _, s := range keys {
		if strings.Contains(string(data), s) {
			t.Errorf("without a plan the JSON has %q", s)
		}
	}

	// In a planned report, an order without a plan has three empty cells.
	html, _ = generate(t, "unfilled")
	if !strings.Contains(string(html), `<td></td><td></td><td></td></tr>`) {
		t.Error("the unplanned order has no empty plan cells")
	}
}

func TestOutputsHoldNoAccountOrOrderID(t *testing.T) {
	for _, name := range fixtures {
		file, err := os.Open(filepath.Join("testdata", name, "trades.csv"))
		if err != nil {
			t.Fatal(err)
		}
		rows, err := csv.NewReader(file).ReadAll()
		file.Close()
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, row := range rows[1:] {
			for _, id := range row[:2] {
				bare := strings.ReplaceAll(id, "-", "")
				ids = append(ids, id, bare, strings.TrimLeft(bare, "0"))
			}
		}
		html, data := generate(t, name)
		for output, content := range map[string]string{"html": string(html), "json": string(data)} {
			for _, id := range ids {
				if strings.Contains(content, id) || strings.Contains(strings.ReplaceAll(content, "-", ""), id) {
					t.Errorf("%s %s holds identifier %q", name, output, id)
				}
			}
		}
	}
}

const header = tradesHeader + "\n"

func run(trades, plan, prices string) (string, string, error) {
	in := Inputs{Trades: strings.NewReader(header + trades)}
	if plan != "" {
		in.Plan = strings.NewReader(plansHeader + "\n" + plan)
	}
	if prices != "" {
		in.Prices = strings.NewReader(pricesHeader + "\n" + prices)
	}
	html, data, err := Generate(in)
	return string(html), string(data), err
}

func TestIdentifierInCopiedTextIsRefused(t *testing.T) {
	const trade = "999-01-234567,0000117842,2026-12-01,09:00:00,005930,삼성전자,buy,2,1,70000,0,0\n"
	cases := map[string]struct{ trades, plan, prices string }{
		"name":               {trades: strings.Replace(trade, "삼성전자", "삼성전자 99901234567", 1)},
		"symbol":             {trades: strings.Replace(trade, "005930", "0000117842", 1)},
		"reason account":     {trades: trade, plan: "999-01-234567,2026-12-01,0000117842,70000,계좌 999 01 234567 확인\n"},
		"reason short order": {trades: trade, plan: "999-01-234567,2026-12-01,0000117842,70000,주문 117842 정정\n"},
		"price source":       {trades: trade, prices: "005930,71000,0000117842 화면,2026-12-04\n"},
		"grouped digits":     {trades: trade, plan: "999-01-234567,2026-12-01,0000117842,70000,\"주문 117,842 정정\"\n"},
		"spaced digits":      {trades: trade, plan: "999-01-234567,2026-12-01,0000117842,70000,주문 117 842 정정\n"},
		"full-width account": {trades: trade, plan: "999-01-234567,2026-12-01,0000117842,70000,９９９０１２３４５６７\n"},
		// 8+2 account numbers are often written without the product code.
		"account without suffix": {
			trades: strings.Replace(trade, "999-01-234567", "12345678-01", 1),
			prices: "005930,71000,12345678 화면,2026-12-04\n",
		},
	}
	for name, c := range cases {
		_, _, err := run(c.trades, c.plan, c.prices)
		if err == nil || !strings.Contains(err.Error(), "account number or order ID") {
			t.Errorf("%s: err = %v", name, err)
		} else if strings.Contains(err.Error(), "117842") || strings.Contains(err.Error(), "234567") {
			t.Errorf("%s: the error repeats an identifier: %v", name, err)
		}
	}
}

// A product name or a date can hold the digits of an order ID without its
// leading zeros; neither was typed in as an identifier.
func TestDigitsOfNameOrDateAreNotAnOrderID(t *testing.T) {
	const trade = "999-01-234567,0000002050,2026-12-01,09:00:00,005930,삼성전자,buy,2,1,70000,0,0\n"
	dated := strings.Replace(trade, "0000002050", "0000002026", 1)
	cases := map[string]struct{ trades, prices, want string }{
		"name":                              {trades: strings.Replace(trade, "삼성전자", "KODEX TDF2050액티브", 1), want: "KODEX TDF2050액티브"},
		"dotted date":                       {trades: dated, prices: "005930,71000,KRX 2026.12.04,2026-12-04\n", want: "KRX 2026.12.04"},
		"dashed date":                       {trades: dated, prices: "005930,71000,KRX 2026-12-04,2026-12-04\n", want: "KRX 2026-12-04"},
		"slashed date in full-width digits": {trades: dated, prices: "005930,71000,KRX ２０２６/１２/０４ 종가,2026-12-04\n", want: "KRX ２０２６/１２/０４ 종가"},
		"grouped after a Latin letter":      {trades: strings.Replace(trade, "삼성전자", "\"KODEX TDF2,050액티브\"", 1), want: "KODEX TDF2,050액티브"},
		// The date starts inside an earlier run of the same shape.
		"date after digit groups": {trades: dated, prices: "005930,71000,9999-99-2026.12.04,2026-12-04\n", want: "9999-99-2026.12.04"},
	}
	for name, c := range cases {
		html, data, err := run(c.trades, "", c.prices)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if !strings.Contains(html, c.want) || !strings.Contains(data, c.want) {
			t.Errorf("%s: a report lacks %q", name, c.want)
		}
	}
}

func TestIdentifierNextToNameOrDateDigitsIsRefused(t *testing.T) {
	const trade = "999-01-234567,0000002050,2026-12-01,09:00:00,005930,삼성전자,buy,2,1,70000,0,0\n"
	dated := strings.Replace(trade, "0000002050", "0000002026", 1)
	price := func(source string) string { return "005930,71000,\"" + source + "\",2026-12-04\n" }
	cases := map[string]struct{ trades, plan, prices, column string }{
		"full order ID in name": {trades: strings.Replace(trade, "삼성전자", "삼성전자 0000002050", 1), column: "name"},
		"account part in name":  {trades: strings.Replace(trade, "삼성전자", "삼성전자 99901234", 1), column: "name"},
		// In a name only a number straight after a Latin letter is let through.
		"short order in name":      {trades: strings.Replace(trade, "삼성전자", "삼성전자 주문 2050", 1), column: "name"},
		"labelled order in name":   {trades: strings.Replace(trade, "삼성전자", "주문번호2050", 1), column: "name"},
		"spaced year in name":      {trades: strings.Replace(trade, "삼성전자", "TIGER TDF 2050", 1), column: "name"},
		"grouped after a space":    {trades: strings.Replace(trade, "삼성전자", "\"TIGER TDF 2,050\"", 1), column: "name"},
		"Latin letter after order": {trades: strings.Replace(trade, "삼성전자", "삼성전자 2050ETF", 1), column: "name"},
		"short order in source":    {trades: trade, prices: price("주문 2050"), column: "source"},
		"unreal date":              {trades: dated, prices: price("2026.13.40"), column: "source"},
		"mixed separators":         {trades: dated, prices: price("2026.12-04"), column: "source"},
		"digit after date":         {trades: dated, prices: price("2026.12.041"), column: "source"},
		"lone year":                {trades: dated, prices: price("KRX 2026"), column: "source"},
		"grouped outside a date":   {trades: trade, prices: price("KRX 2026.12.04 주문 2,050"), column: "source"},
		// The account rule still reads a date as digits.
		"account part as a date": {trades: strings.Replace(trade, "999-01-234567", "20261204-01", 1), prices: price("KRX 2026.12.04"), column: "source"},
		"short order in reason":  {trades: trade, plan: "999-01-234567,2026-12-01,0000002050,70000,2050\n", column: "unfilled_reason"},
	}
	for name, c := range cases {
		_, _, err := run(c.trades, c.plan, c.prices)
		if err == nil || !strings.Contains(err.Error(), "column "+c.column+" holds an account number or order ID") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestOrderNumberReusedOnAnotherDayIsAnotherOrder(t *testing.T) {
	_, data, err := run("1111,0001,2026-12-01,09:00:00,005930,A,buy,1,1,100,0,0\n"+
		"1111,0001,2026-12-02,09:00:00,005930,A,buy,1,1,200,0,0\n"+
		"2222,0001,2026-12-02,09:00:00,005930,A,buy,1,1,300,0,0\n", "", "")
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		Orders    []struct{ Ref, Account string }
		Positions []struct {
			Account  string
			Quantity int
		}
	}
	if err := json.Unmarshal([]byte(data), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Orders) != 3 || report.Orders[2].Account != "A2" || len(report.Positions) != 2 || report.Positions[0].Quantity != 2 {
		t.Errorf("got %+v", report)
	}
}

// A sale of shares bought before the file has no known cost, and neither has
// anything held in that symbol afterwards.
func TestUnknownCostIsNotShownAsProfit(t *testing.T) {
	html, data, err := run("1111,0001,2026-12-01,09:00:00,005930,A,buy,1,1,100,0,0\n"+
		"1111,0002,2026-12-02,09:00:00,005930,A,sell,3,3,200,0,0\n"+
		"1111,0003,2026-12-03,09:00:00,005930,A,buy,2,2,150,0,0\n"+
		"1111,0004,2026-12-04,09:00:00,005930,A,sell,1,1,300,0,0\n", "", "005930,400,test,2026-12-04\n")
	if err != nil {
		t.Fatal(err)
	}
	flat := compact(t, []byte(data))
	if strings.Count(flat, `"realized_pnl":null`) != 4 || strings.Count(flat, `"cost_unknown":true`) != 3 {
		t.Errorf("orders: %s", flat)
	}
	if !strings.Contains(flat, `"quantity":1,"avg_cost":null,"cost_unknown":true,"price":400,"price_source":"test","price_date":"2026-12-04","unrealized_pnl":null`) {
		t.Errorf("position: %s", flat)
	}
	if !strings.Contains(html, "원가 불명") {
		t.Error("the page does not say the cost is unknown")
	}
}

func TestBadInputIsRefused(t *testing.T) {
	const trade = "1111,0001,2026-12-01,09:00:00,005930,A,buy,2,2,100,0,0\n"
	cases := map[string]struct{ trades, plan, prices, want string }{
		"overfill":          {trades: trade + trade, want: "more than order_qty"},
		"mixed order":       {trades: trade + strings.Replace(trade, "buy", "sell", 1), want: "differs from line 2"},
		"short id":          {trades: strings.Replace(trade, "0001", "1", 1), want: "column order_id"},
		"separator":         {trades: strings.Replace(trade, ",100,", `,"1,000",`, 1), want: "column fill_price"},
		"price on no fill":  {trades: strings.Replace(trade, "2,2,100", "2,0,100", 1), want: "column fill_qty"},
		"unmatched plan":    {trades: trade, plan: "1111,2026-12-01,0009,100,\n", want: "no order"},
		"reason when full":  {trades: trade, plan: "1111,2026-12-01,0001,100,late\n", want: "fully filled"},
		"duplicate plan":    {trades: trade, plan: "1111,2026-12-01,0001,100,\n1111,2026-12-01,0001,100,\n", want: "already has a plan"},
		"duplicate price":   {trades: trade, prices: "005930,1,s,2026-12-04\n005930,2,s,2026-12-04\n", want: "already has a price"},
		"price without day": {trades: trade, prices: "005930,1,s,\n", want: "column date"},
		// A dropped fraction of a second would reorder fills and change profit.
		"fraction of second": {trades: strings.Replace(trade, "09:00:00", "09:00:00.900", 1), want: "column time"},
		"one-digit hour":     {trades: strings.Replace(trade, "09:00:00", "9:00:00", 1), want: "column time"},
		"three decimals":     {trades: strings.Replace(trade, ",100,", ",0.004,", 1), want: "column fill_price"},
		"not UTF-8":          {trades: strings.Replace(trade, ",A,", ",\xbb\xef\xbc\xba,", 1), want: "UTF-8"},
		"after a blank line": {trades: trade + "\n" + strings.Replace(trade, "buy", "hold", 1), want: "trades line 4:"},
	}
	for name, c := range cases {
		if _, _, err := run(c.trades, c.plan, c.prices); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
	if _, _, err := Generate(Inputs{Trades: strings.NewReader("주문번호,체결가\n1,2\n")}); err == nil || !strings.Contains(err.Error(), "unsupported format") {
		t.Errorf("unknown header: err = %v", err)
	}
}
