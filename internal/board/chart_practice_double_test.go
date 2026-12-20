package board

import (
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func TestPracticeDoubleEntriesAndManagement(t *testing.T) {
	row := predictions.PracticeRow{Market: "upbit", Direction: "bull", CursorAt: practiceBase, Deadline: 14}
	neck := big.NewRat(100, 1)
	levels := chartseries.DoublePriceLevels{
		Stop: big.NewRat(90, 1), MinTarget: big.NewRat(105, 1), MaxTarget: big.NewRat(110, 1),
	}
	bars := []chartBar{
		practiceTestBar(0, "100", "95", "99"),
		practiceTestBar(1, "104", "98", "100"),
		practiceTestBar(2, "103", "99", "101"),
		practiceTestBar(3, "104", "99", "102"),
		practiceTestBar(4, "106", "103", "105"),
		practiceTestBar(5, "108", "101", "104"),
		practiceTestBar(6, "111", "103", "110"),
	}
	out, event := observePracticeDouble(row, bars, bars[6].End, true, neck, levels)
	if event.Key != "evaluated" ||
		out.Break.Fill.At != bars[3].At || out.Break.Entry != "102" || out.Break.Exit.Key != "break_even" || out.Break.R != "0.125" ||
		out.Retest.Fill.At != bars[3].At || out.Retest.Entry != "100" || out.Retest.Exit.Key != "max_target" || out.Retest.R != "0.75" {
		t.Fatalf("filled outcomes: %+v, event %+v", out, event)
	}

	bars[3].LowS = "100"
	for i := len(bars); i <= 13; i++ {
		bars = append(bars, practiceTestBar(i, "111", "100", "109"))
	}
	out, event = observePracticeDouble(row, bars, bars[len(bars)-1].End, true, neck, levels)
	if event.Key != "evaluated" || out.Retest.Fill.Key != "retest_unfilled" || out.Retest.Fill.At != bars[12].At || out.Retest.R != "" {
		t.Fatalf("unfilled outcomes: %+v, event %+v", out, event)
	}
}

func TestPracticeDoubleFormAndReveal(t *testing.T) {
	bars := []chartBar{
		practiceTestBar(0, "96", "90", "94"),
		practiceTestBar(1, "100", "94", "99"),
		practiceTestBar(2, "96", "91", "95"),
		practiceTestBar(3, "103", "99", "101"),
		practiceTestBar(4, "104", "99", "102"),
	}
	form := url.Values{
		"kind": {"double_bottom"}, "deadline": {"14"}, "double_entry": {"retest_limit"},
		"double_first_shape": {"adam"}, "double_second_shape": {"eve"},
	}
	for i, key := range []string{"double_first_t", "double_neck_t", "double_second_t"} {
		form.Set(key, practiceBarTime(bars[i]))
	}
	req := httptest.NewRequest("POST", "/", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	row, _, ok := practiceForm(req, "upbit", "KRW-BTC", "1h", bars[3].At, bars[:4])
	if !ok || row.Direction != "bull" || row.Stop != "90.9" || row.Target != "110" || row.Double.EntryStyle != doubleRetestLimit {
		t.Fatalf("double plan: %+v, %t", row, ok)
	}
	record := practiceRecord{PracticeRow: row}
	fillPracticeDoubleRecord(&record, bars, bars[3].End, false)
	if record.DoubleAnswer != "" || len(record.DoubleTrades) != 0 {
		t.Fatalf("answer leaked before reveal: %+v", record)
	}
	fillPracticeDoubleRecord(&record, bars, bars[4].End, true)
	if record.DoubleAnswer == "" || len(record.DoubleTrades) != 2 ||
		record.DoubleTrades[0].EntryPrice != "102" || record.DoubleTrades[1].EntryPrice != "100" {
		t.Fatalf("answer and entries at reveal: %+v", record)
	}
	bars[2].CloseS = "101"
	req = httptest.NewRequest("POST", "/", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if _, _, ok := practiceForm(req, "upbit", "KRW-BTC", "1h", bars[3].At, bars[:4]); ok {
		t.Fatal("accepted a breakout that closed on the earlier second anchor")
	}
}

func TestPracticeDoubleSaveAndReveal(t *testing.T) {
	h, mem, _ := practiceHandler(t)
	form := url.Values{
		"kind": {"double_bottom"}, "deadline": {"3"}, "double_entry": {"retest_limit"},
		"double_first_shape": {"adam"}, "double_second_shape": {"eve"},
		"double_first_t":  {strconv.FormatInt(practiceSlot(0), 10)},
		"double_neck_t":   {strconv.FormatInt(practiceSlot(2), 10)},
		"double_second_t": {strconv.FormatInt(practiceSlot(4), 10)},
	}
	cursor := strconv.FormatInt(practiceSlot(4), 10)
	action := strings.Replace(practiceURL("upbit", "KRW-BTC", "1h", cursor, 0), "/symbol/chart?", "/symbol/chart/practice?", 1)
	r := httptest.NewRequest("POST", action, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://example.com")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, r)
	if res.Code != http.StatusSeeOther || len(mem.rows) != 1 || mem.rows[0].Double == nil {
		t.Fatalf("save status = %d, records = %+v", res.Code, mem.rows)
	}
	row := mem.rows[0]
	if row.OwnerEmail != "op@example.com" || row.RRSide != "long" || row.RREntry != "16" || row.RRStop != "11.44" || row.RRTarget != "22" {
		t.Fatalf("owned risk inputs: %+v", row)
	}
	page := request(t, h, http.MethodGet, res.Header().Get("Location"), false, http.StatusOK)
	if strings.Contains(page, "탐지 결과 ·") {
		t.Fatal("answer shown before reveal")
	}
	atSave := request(t, h, http.MethodGet, practicePageLink(t, page, "현재까지 결과 확인"), false, http.StatusOK)
	requireText(t, atSave, `data-outcome="pending"`)
	demand := request(t, h, http.MethodGet, practicePageLink(t, atSave, "다음 5봉"), false, http.StatusOK)
	requireText(t, demand, "탐지 결과 · 일치하는 패턴 없음", "돌파 다음 봉 · 돌파 미체결", "넥라인 되돌림 지정가 (선택) · 리테스트 미체결")
	for _, contact := range []string{"상단 접촉", "중간 접촉", "하단 접촉", "종가 이탈"} {
		if strings.Contains(demand, contact) {
			t.Fatalf("double plan leaked box contact %q", contact)
		}
	}
}

func TestPracticeDoubleTopLimitAfterBreakoutDeadline(t *testing.T) {
	row := predictions.PracticeRow{Market: "upbit", Direction: "bear", CursorAt: practiceBase, Deadline: 1}
	neck := big.NewRat(100, 1)
	levels := chartseries.DoublePriceLevels{
		Stop: big.NewRat(110, 1), MinTarget: big.NewRat(95, 1), MaxTarget: big.NewRat(90, 1),
	}
	bars := []chartBar{
		practiceTestBar(0, "104", "100", "101"),
		practiceTestBar(1, "102", "97", "98"),
	}
	for i := 2; i <= 10; i++ {
		bars = append(bars, practiceTestBar(i, "100", "97", "98"))
	}
	out, event := observePracticeDouble(row, bars, bars[10].End, true, neck, levels)
	if event.Key != "pending" || out.Retest.Fill.Key != "" {
		t.Fatalf("retest closed before its tenth bar: %+v %v", out.Retest, event)
	}
	bars = append(bars, practiceTestBar(11, "101", "97", "99"))
	out, event = observePracticeDouble(row, bars, bars[11].End, true, neck, levels)
	if event.Key != "deadline_exit" || !out.Retest.Fill.At.Equal(bars[11].At) || out.Retest.R != "0.1" {
		t.Fatalf("tenth-bar retest: %+v %v", out.Retest, event)
	}
}

func doubleReviewRow() predictions.PracticeRow {
	bars := []chartBar{
		practiceTestBar(0, "96", "90", "94"),
		practiceTestBar(1, "100", "94", "99"),
		practiceTestBar(2, "96", "90", "95"),
	}
	return predictions.PracticeRow{
		Market: "upbit", Kind: chartseries.PatternDoubleBottom, Direction: "bull", TF: "1h",
		CursorAt: bars[2].At, Deadline: 12, Double: &predictions.PracticeDoubleAnchors{
			First:  predictions.PracticeDiamondPoint{At: bars[0].At, Price: "90"},
			Neck:   predictions.PracticeDiamondPoint{At: bars[1].At, Price: "100"},
			Second: predictions.PracticeDiamondPoint{At: bars[2].At, Price: "90"},
		},
	}
}

func TestPracticeDoubleRevealRequiresDeadlineOrExplicitRequest(t *testing.T) {
	row := doubleReviewRow()
	bars := []chartBar{
		practiceTestBar(0, "96", "90", "94"), practiceTestBar(1, "100", "94", "99"),
		practiceTestBar(2, "96", "90", "95"), practiceTestBar(3, "103", "99", "102"),
		practiceTestBar(4, "104", "88", "101"),
	}
	record := practiceRecord{PracticeRow: row}
	fillPracticeDoubleRecord(&record, bars, bars[4].End, false)
	if record.Outcome.Key != "pending" || record.DoubleAnswer != "" || len(record.DoubleTrades) != 0 {
		t.Errorf("automatic reveal before deadline: %+v", record)
	}
	record = practiceRecord{PracticeRow: row}
	fillPracticeDoubleRecord(&record, bars[2:], bars[4].End, true)
	if record.DoubleAnswer != "탐지 결과 · 앵커 봉 자료 부족" || len(record.DoubleTrades) != 2 {
		t.Fatalf("missing pre-cursor history after explicit reveal: %+v", record)
	}
}

func TestPracticeDoubleUsesIndependentDeadlineAndGapFill(t *testing.T) {
	row := doubleReviewRow()
	row.Deadline = 3
	bars := []chartBar{
		practiceTestBar(0, "96", "90", "94"), practiceTestBar(1, "100", "94", "99"),
		practiceTestBar(2, "96", "90", "95"), practiceTestBar(3, "103", "99", "102"),
		practiceTestBar(4, "104", "101", "102"), practiceTestBar(5, "104", "101", "103"),
		practiceTestBar(6, "112", "104", "110"),
	}
	record := practiceRecord{PracticeRow: row}
	fillPracticeDoubleRecord(&record, bars, bars[6].End, true)
	if trade := record.DoubleTrades[0]; trade.Exit.Key != "deadline_exit" || trade.Exit.At != practiceTime(bars[5].At) {
		t.Errorf("pending retest extended the breakout trade: %+v", trade)
	}
	bars[4] = practiceTestBar(4, "102", "98", "99")
	record = practiceRecord{PracticeRow: row}
	fillPracticeDoubleRecord(&record, bars, bars[6].End, true)
	if trade := record.DoubleTrades[1]; trade.EntryPrice != "99" {
		t.Fatalf("gap-through buy limit: %+v", trade)
	}
}

func TestRRDoublePracticeMissingMarketProvider(t *testing.T) {
	row := doubleReviewRow()
	row.Market = "binance"
	req := httptest.NewRequest("GET", "/risk-reward-record", nil)
	status, realised := rrDoublePracticeOutcome(server{chart: practiceChartSource(nil)}, req, row)
	if status != "자료 부족" || realised != nil {
		t.Fatalf("missing Binance provider: %q %v", status, realised)
	}
}
