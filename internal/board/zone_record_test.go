package board

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/zonerecord"
	"github.com/mgh3326/factortrail/internal/zonev1"
)

// memZoneRecords is the record store over synthetic records.
type memZoneRecords struct {
	records         []zonerecord.Record
	scans           map[string]time.Time
	readErr, oneErr error
	scanErr         error
}

func (m *memZoneRecords) ReadZoneRecordList(_ context.Context, rule string) ([]zonerecord.Record, map[string]time.Time, error) {
	if m.readErr != nil {
		return nil, nil, m.readErr
	}
	if m.scanErr != nil {
		return nil, nil, m.scanErr
	}
	if rule != zonerecord.Rule {
		return nil, nil, nil
	}
	out := slices.Clone(m.records)
	slices.SortFunc(out, func(a, b zonerecord.Record) int {
		if c := b.FormedOpen.Compare(a.FormedOpen); c != 0 {
			return c
		}
		return strings.Compare(a.Symbol, b.Symbol)
	})
	return out, m.scans, nil
}

func (m *memZoneRecords) ZoneRecord(_ context.Context, rule, symbol string, formed time.Time) (zonerecord.Record, bool, error) {
	for _, r := range m.records {
		if rule == zonerecord.Rule && r.Symbol == symbol && r.FormedOpen.Equal(formed) {
			return r, true, m.oneErr
		}
	}
	return zonerecord.Record{}, false, m.oneErr
}

var zoneRecordStart = time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC)

// zoneRecordOf is a synthetic record formed hours after the start. exit names
// a closed end; state is used without one, and "" leaves the zone waiting.
func zoneRecordOf(symbol string, hours int, state, exit, reason string) zonerecord.Record {
	formed := zoneRecordStart.Add(time.Duration(hours) * time.Hour)
	confirmed := formed.Add(time.Hour)
	record := zonerecord.Record{Candidate: zonerecord.Candidate{
		Rule: zonerecord.Rule, Symbol: symbol, FormedOpen: formed, ConfirmedAt: confirmed,
		Top: "105.000", Mid: "103.000", Bottom: "101.0", Stop: "99", Average: "102.5", Risk: "3.5",
		StopPercent: "3.414634146341", FirstSeenAt: confirmed,
	}}
	if exit != "" {
		state = zonev1.Closed
	}
	if state == "" {
		return record
	}
	o := &zonerecord.Outcome{
		Rule: zonerecord.Rule, Symbol: symbol, FormedOpen: formed, State: state, Exit: exit,
		T1: "110", Reward: "2.142857142857", Eligible: reason == "", Reason: reason,
	}
	touched := confirmed.Add(time.Hour)
	at := func(minute int) time.Time { return touched.Add(time.Duration(minute) * time.Minute) }
	switch state {
	case zonev1.Closed:
		o.TouchOpen = &touched
		o.GrossR, o.NetR = "1.071428571429", "1.011785714286"
		o.Executions = []zonerecord.Execution{
			{Kind: "fill", At: at(3), Price: "105", Weight: "0.25", Reason: zonev1.ExecutionRung},
			{Kind: "fill", At: at(12), Price: "101", Weight: "0.5", Reason: zonev1.ExecutionRung},
			// Out of order on purpose: the page lists by time.
			{Kind: "fill", At: at(7), Price: "103", Weight: "0.25", Reason: zonev1.ExecutionRung},
			{Kind: "exit", At: at(30), Price: "110", Weight: "0.5", Reason: zonev1.ExecutionTarget1},
			{Kind: "exit", At: at(45), Price: "102.5", Weight: "0.5", Reason: zonev1.ExecutionBreakeven},
		}
	case zonev1.Unfilled:
		o.GrossR, o.NetR = "0.000000000000", "0.000000000000"
	}
	record.Outcome = o
	return record
}

func zoneRecordFreeze(t *testing.T, now time.Time) {
	t.Helper()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
}

func zoneRecordHandler(t *testing.T, store *memZoneRecords) http.Handler {
	t.Helper()
	h, err := New(&fixture{}, WithZoneRecord(store))
	if err != nil {
		t.Fatal(err)
	}
	return withOperator(h, "op@example.com")
}

func zoneRecordPath(r zonerecord.Record) string { return zoneRecordURL(r.Symbol, r.FormedOpen) }

// zoneRecordEnds holds one record of every end state of 돌아보기.
func zoneRecordEnds() []struct {
	record   zonerecord.Record
	group    string
	sentence string
} {
	type end = struct {
		record   zonerecord.Record
		group    string
		sentence string
	}
	return []end{
		{zoneRecordOf("BTCUSDT", 0, "", zonev1.ExitStopped, ""), "판정 대상", "1차 목표 전에 손절에 닿았습니다"},
		{zoneRecordOf("ETHUSDT", 1, "", zonev1.ExitBreakeven, ""), "판정 대상", "절반은 목표에서 팔고 나머지는 평균가에서 끝났습니다"},
		{zoneRecordOf("SOLUSDT", 2, "", zonev1.ExitTarget2, ""), "판정 대상", "두 목표에 모두 닿았습니다"},
		{zoneRecordOf("XRPUSDT", 3, "", zonev1.ExitT1Expiry, ""), "판정 대상", "절반을 판 뒤 48시간이 지나 정리했습니다"},
		{zoneRecordOf("BNBUSDT", 4, "", zonev1.ExitExpiryOpen, ""), "판정 대상", "목표도 손절도 닿지 않고 48시간이 지났습니다"},
		{zoneRecordOf("DOGEUSDT", 5, zonev1.Unfilled, "", ""), "미체결", "48시간 동안 가격이 오지 않았습니다"},
		{zoneRecordOf("BTCUSDT", 6, zonev1.GapMinutes, "", ""), "자료 빠짐", "분봉이 빠져 결과를 정하지 못했습니다"},
		{zoneRecordOf("ETHUSDT", 7, "", "", ""), "대기", "아직 진행 중입니다"},
		{zoneRecordOf("SOLUSDT", 8, "", zonev1.ExitStopped, zonev1.ReasonRewardTooSmall), "자격 미달", "1차 목표 전에 손절에 닿았습니다"},
	}
}

func zoneRecordEndStore() *memZoneRecords {
	store := &memZoneRecords{}
	for _, e := range zoneRecordEnds() {
		store.records = append(store.records, e.record)
	}
	return store
}

// zoneRecordWords checks that every page defines its words once, before it
// uses them, and says what the figures are.
func zoneRecordWords(t *testing.T, body string) {
	t.Helper()
	main := body[strings.Index(body, "<main>"):]
	for _, word := range []string{"손절", "1차 목표", "손익비", "R"} {
		definition := "<dt>" + word + "</dt><dd>"
		at := strings.Index(main, definition)
		if strings.Count(main, definition) < 1 || at < 0 {
			t.Errorf("%s is not defined", word)
			continue
		}
		if before := main[:at]; word != "R" && strings.Contains(before, word) {
			t.Errorf("%s is used before its definition", word)
		}
	}
	requireText(t, body, "모의 체결", "거래소 1분봉", "주문은 낸 적이 없습니다", "한쪽 0.1%의 수수료를 이미 뺐습니다")
}

// Acceptance 5 and 7: every end state has its page.
func TestZoneRecordPageOfEveryEndState(t *testing.T) {
	h := zoneRecordHandler(t, zoneRecordEndStore())
	for _, e := range zoneRecordEnds() {
		body := request(t, h, http.MethodGet, zoneRecordPath(e.record), false, http.StatusOK)
		requireText(t, body, "<strong>"+e.group+"</strong>", "<p>"+e.sentence+"</p>",
			"1. 왜 여기였나", "2. 계획", "3. 실제로 일어난 일", "4. 결과", "5. 돌아보기")
		zoneRecordWords(t, body)
		if excluded := strings.Contains(body, "판정에는 넣지 않습니다"); excluded != (e.group == "자격 미달") {
			t.Errorf("%s: excluded note %v", e.group, excluded)
		}
		rejectText(t, body, "나중에 찾아 채운 기록")
	}
}

// Acceptance 7: the closed eligible zone shows its whole plan and history.
func TestZoneRecordClosedTradePage(t *testing.T) {
	record := zoneRecordOf("BTCUSDT", 0, "", zonev1.ExitBreakeven, "")
	body := request(t, zoneRecordHandler(t, &memZoneRecords{records: []zonerecord.Record{record}}),
		http.MethodGet, "/zone-record/BTCUSDT/20261223T060000Z", false, http.StatusOK)
	requireText(t, body,
		"<dt>구역 위</dt><dd>105</dd>", "<dt>구역 아래</dt><dd>101</dd>",
		"2026-12-23 15:00 ~ 16:00 KST (세 번째 봉)", "<dt>구역 확정</dt><dd>2026-12-23 16:00 KST</dd>",
		"<dt>첫째 매수가</dt><dd>105 (비중 25%)</dd>", "<dt>둘째 매수가</dt><dd>103 (비중 25%)</dd>",
		"<dt>셋째 매수가</dt><dd>101 (비중 50%)</dd>", "<dt>평균 매수가</dt><dd>102.5</dd>",
		"<dt>손절가</dt><dd>99</dd>", "<dt>손절 폭</dt><dd>3.41%</dd>",
		"<dt>1차 목표</dt><dd>110</dd>", "<dt>손익비</dt><dd>2.14</dd>",
		"<dt>손절 폭 2% 이상</dt><dd>충족 (3.41%)</dd>", "<dt>손익비 2 이상</dt><dd>충족 (2.14)</dd>",
		"<dt>총 R</dt><dd>&#43;1.07R</dd>", "<dt>순 R</dt><dd>&#43;1.01R</dd>", "<dt>수수료 (총 R − 순 R)</dt><dd>0.06R</dd>",
	)
	var previous int
	for _, line := range []string{
		"<time>2026-12-23 17:03 KST</time><br>나눠 사기 · 가격 105 · 비중 25%",
		"<time>2026-12-23 17:07 KST</time><br>나눠 사기 · 가격 103 · 비중 25%",
		"<time>2026-12-23 17:12 KST</time><br>나눠 사기 · 가격 101 · 비중 50%",
		"<time>2026-12-23 17:30 KST</time><br>1차 목표에서 절반 팔기 · 가격 110 · 비중 50%",
		"<time>2026-12-23 17:45 KST</time><br>평균가에서 나머지 팔기 · 가격 102.5 · 비중 50%",
	} {
		at := strings.Index(body, line)
		if at <= previous {
			t.Errorf("execution missing or out of time order: %s", line)
		}
		previous = at
	}
}

func TestZoneRecordPlanNotesAndConditions(t *testing.T) {
	// The percent shows 2.00% but the exact distance is under 2%.
	tight := zoneRecordOf("BTCUSDT", 0, "", zonev1.ExitStopped, zonev1.ReasonStopTooSmall)
	tight.Average, tight.Risk, tight.StopPercent = "100", "1.999999", "1.999999"
	untouched := zoneRecordOf("ETHUSDT", 1, zonev1.Unfilled, "", zonev1.ReasonTargetNotAboveZone)
	untouched.Outcome.T1, untouched.Outcome.Reward, untouched.Backfilled = "104", "0.428571428571", true
	unknown := zoneRecordOf("SOLUSDT", 2, "", zonev1.ExitTarget2, "")
	unknown.Outcome.Executions[0].Reason = "liquidated_by_moon"
	waiting := zoneRecordOf("XRPUSDT", 3, "", "", "")
	h := zoneRecordHandler(t, &memZoneRecords{records: []zonerecord.Record{tight, untouched, unknown, waiting}})

	body := request(t, h, http.MethodGet, zoneRecordPath(tight), false, http.StatusOK)
	requireText(t, body, "<dt>손절 폭 2% 이상</dt><dd>미달 (2.00%)</dd>", "손절 폭이 2%보다 좁았습니다. 판정에는 넣지 않습니다.")
	body = request(t, h, http.MethodGet, zoneRecordPath(untouched), false, http.StatusOK)
	requireText(t, body, "나중에 찾아 채운 기록", "마지막으로 잡았던 임시 값입니다", "<dt>손익비 2 이상</dt><dd>미달 (0.43)</dd>",
		"저장된 체결이 없습니다", "<dt>순 R</dt><dd>0.00R</dd>")
	requireText(t, request(t, h, http.MethodGet, zoneRecordPath(unknown), false, http.StatusOK), "liquidated_by_moon · 가격 105")
	body = request(t, h, http.MethodGet, zoneRecordPath(waiting), false, http.StatusOK)
	requireText(t, body, "<dt>1차 목표</dt><dd>아직 없음</dd>", "<dt>손익비 2 이상</dt><dd>아직 알 수 없음</dd>",
		"결과가 정해지지 않아 R이 없습니다", "저장된 체결이 없습니다")
	rejectText(t, body, "임시 값")
}

func TestZoneRecordIneligibleReasonSentences(t *testing.T) {
	for reason, sentence := range map[string]string{
		zonev1.ReasonStopTooSmall:       "손절 폭이 2%보다 좁았습니다",
		zonev1.ReasonTargetNotAboveZone: "1차 목표가 구역 위에 있지 않았습니다",
		zonev1.ReasonRewardTooSmall:     "손익비가 2에 못 미쳤습니다",
	} {
		record := zoneRecordOf("BTCUSDT", 0, "", zonev1.ExitStopped, reason)
		h := zoneRecordHandler(t, &memZoneRecords{records: []zonerecord.Record{record}})
		requireText(t, request(t, h, http.MethodGet, zoneRecordPath(record), false, http.StatusOK),
			sentence+". 판정에는 넣지 않습니다.")
	}
}

// Acceptance 5 and 6: the list, its figures and its filters.
func TestZoneRecordListFiguresAndFilters(t *testing.T) {
	now := zoneRecordStart.Add(100 * time.Hour)
	zoneRecordFreeze(t, now)
	store := zoneRecordEndStore()
	store.scans = map[string]time.Time{
		"BTCUSDT": now.Add(-4 * time.Hour), "ETHUSDT": now.Add(-time.Hour), "SOLUSDT": now,
		"XRPUSDT": now, "BNBUSDT": now,
	}
	h := zoneRecordHandler(t, store)
	body := request(t, h, http.MethodGet, "/zone-record", false, http.StatusOK)
	zoneRecordWords(t, body)
	requireText(t, body,
		"<strong>5/50</strong> · 아직 판정 전", "<dt>평균 순 R</dt><dd>&#43;1.01R</dd>", "<dt>평균 총 R</dt><dd>&#43;1.07R</dd>",
		"<dt>승 / 패</dt><dd>5 / 0</dd>", "지금 1주", "<dt>대기</dt><dd>1건</dd>", "<dt>미체결</dt><dd>1건</dd>",
		"<dt>자료 빠짐</dt><dd>1건</dd>", "<dt>자격 미달</dt><dd>1건</dd>", "<div>손익비 부족 1건</div>",
		"<div>손절 폭 부족 0건</div>", "<div>목표가 구역 위에 없음 0건</div>", "<dt>기록 시작</dt><dd>2026-12-23 14:03 KST</dd>")
	rejectText(t, body, "판정:", "다음</a>")
	for symbol, stopped := range map[string]bool{"BTCUSDT": true, "ETHUSDT": false, "DOGEUSDT": true} {
		line := regexp.MustCompile(`<dt>` + symbol + `</dt><dd>[^\n]*</dd>`).FindString(body)
		if line == "" || strings.Contains(line, "기록이 멈춤") != stopped {
			t.Errorf("%s: %q", symbol, line)
		}
	}
	requireText(t, body, "<dt>DOGEUSDT</dt><dd>본 적 없음")

	ends := zoneRecordEnds()
	for _, group := range []struct{ query, label string }{
		{"waiting", "대기"}, {"unfilled", "미체결"}, {"gap", "자료 빠짐"}, {"ineligible", "자격 미달"}, {"judged", "판정 대상"},
	} {
		body := request(t, h, http.MethodGet, "/zone-record?group="+group.query, false, http.StatusOK)
		requireText(t, body, `href="/zone-record?group=`+group.query+`" aria-current="page"`)
		for _, e := range ends {
			if linked := strings.Contains(body, `href="`+zoneRecordPath(e.record)+`"`); linked != (e.group == group.label) {
				t.Errorf("group %s: %s listed %v", group.query, zoneRecordPath(e.record), linked)
			}
		}
	}
	// A row, newest first.
	requireText(t, body, "<dt>계획 손익비</dt><dd>2.14</dd>", "<dt>손절 폭</dt><dd>3.41%</dd>", "<dt>끝</dt><dd>아직 진행 중입니다</dd>")
	if newest, older := strings.Index(body, zoneRecordPath(ends[8].record)), strings.Index(body, zoneRecordPath(ends[0].record)); newest < 0 || older < newest {
		t.Errorf("not newest first: %d %d", newest, older)
	}
}

// Acceptance 2 on the page: the verdict line shows once the sample is settled.
func TestZoneRecordVerdictLine(t *testing.T) {
	zoneRecordFreeze(t, zoneRecordStart.Add(3000*time.Hour))
	store := &memZoneRecords{}
	for i := range zonerecord.SampleSize {
		store.records = append(store.records, zoneRecordOf("BTCUSDT", 30*i, "", zonev1.ExitBreakeven, ""))
	}
	h := zoneRecordHandler(t, store)
	body := request(t, h, http.MethodGet, "/zone-record", false, http.StatusOK)
	requireText(t, body, "<strong>50/50</strong> · 판정: <strong>이익 쪽</strong>", "&#43;1.01R ~ &#43;1.01R (")
	rejectText(t, body, "아직 판정 전")
	store.records = append(store.records, zoneRecordOf("ETHUSDT", 0, "", "", ""))
	requireText(t, request(t, h, http.MethodGet, "/zone-record", false, http.StatusOK), "<strong>50/50</strong> · 아직 판정 전")
}

func TestZoneRecordNextPage(t *testing.T) {
	store := &memZoneRecords{}
	// Two symbols at each hour, so a page ends between them.
	for i := range 60 {
		symbol := []string{"BTCUSDT", "ETHUSDT"}[i%2]
		store.records = append(store.records, zoneRecordOf(symbol, (i+1)/2, "", zonev1.ExitStopped, ""))
	}
	h := zoneRecordHandler(t, store)
	link := regexp.MustCompile(`href="(/zone-record/[A-Z]+/[0-9TZ]+)"`)
	next := regexp.MustCompile(`<a href="(/zone-record\?[^"]+)">다음</a>`)
	for _, query := range []string{"", "?group=judged"} {
		seen := map[string]bool{}
		body := request(t, h, http.MethodGet, "/zone-record"+query, false, http.StatusOK)
		first := link.FindAllStringSubmatch(body, -1)
		for _, m := range first {
			seen[m[1]] = true
		}
		more := next.FindStringSubmatch(body)
		if len(first) != 50 || more == nil {
			t.Fatalf("first page: %d rows, next %v", len(first), more)
		}
		url := strings.ReplaceAll(more[1], "&amp;", "&")
		if (query != "") != strings.Contains(url, "group=judged") {
			t.Errorf("next dropped the filter: %s", url)
		}
		body = request(t, h, http.MethodGet, url, false, http.StatusOK)
		second := link.FindAllStringSubmatch(body, -1)
		for _, m := range second {
			seen[m[1]] = true
		}
		if len(second) != 10 || len(seen) != 60 || next.MatchString(body) {
			t.Errorf("second page: %d rows, %d in all", len(second), len(seen))
		}
		requireText(t, body, `">처음</a>`)
	}
}

// Acceptance 5: what is refused.
func TestZoneRecordRefusals(t *testing.T) {
	store := zoneRecordEndStore()
	record := store.records[0]
	op := zoneRecordHandler(t, store)
	for _, path := range []string{
		"/zone-record/LTCUSDT/20261223T060000Z", "/zone-record/btcusdt/20261223T060000Z",
		"/zone-record/BTCUSDT/20261223T0600Z", "/zone-record/BTCUSDT/2026-12-23T06:00:00Z",
		"/zone-record/BTCUSDT/20261223T060000.5Z", "/zone-record/BTCUSDT/20261323T060000Z",
		"/zone-record/BTCUSDT/20270101T000000Z", "/zone-record?group=all", "/zone-record?after=x&symbol=BTCUSDT",
		"/zone-record?after=20261223T060000Z", "/zone-record?symbol=BTCUSDT", "/zone-record/BTCUSDT",
	} {
		request(t, op, http.MethodGet, path, false, http.StatusNotFound)
	}
	for _, path := range []string{"/zone-record", zoneRecordPath(record)} {
		request(t, op, http.MethodPost, path, false, http.StatusMethodNotAllowed)
		w := httptest.NewRecorder()
		op.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control %q", path, got)
		}

		h, err := New(&fixture{}, WithZoneRecord(store))
		if err != nil {
			t.Fatal(err)
		}
		request(t, h, http.MethodGet, path, false, http.StatusUnauthorized)
		service := httptest.NewRequest(http.MethodGet, path, nil)
		service.Header.Set("X-Service", "probe")
		w = httptest.NewRecorder()
		withOperator(h, "").ServeHTTP(w, service)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s with a service identity: %d", path, w.Code)
		}
	}
}

func TestZoneRecordStoreErrors(t *testing.T) {
	broken := errors.New("synthetic outage")
	record := zoneRecordOf("BTCUSDT", 0, "", zonev1.ExitStopped, "")
	bad := record
	bad.Average = "not a number"
	for name, c := range map[string]struct {
		store *memZoneRecords
		path  string
	}{
		"records": {&memZoneRecords{readErr: broken}, "/zone-record"},
		"scans":   {&memZoneRecords{scanErr: broken}, "/zone-record"},
		"one":     {&memZoneRecords{oneErr: broken, records: []zonerecord.Record{record}}, zoneRecordPath(record)},
		"decimal": {&memZoneRecords{records: []zonerecord.Record{bad}}, zoneRecordPath(record)},
	} {
		body := request(t, zoneRecordHandler(t, c.store), http.MethodGet, c.path, false, http.StatusServiceUnavailable)
		requireText(t, body, "규칙 기록을 불러오지 못했습니다.")
		if strings.Contains(body, "synthetic outage") {
			t.Errorf("%s: the error text is on the page", name)
		}
	}
}

func TestZoneRecordMenuAndRoutesNeedTheStore(t *testing.T) {
	const menu = `<a href="/zone-record">규칙 기록</a></nav>`
	requireText(t, request(t, zoneRecordHandler(t, zoneRecordEndStore()), http.MethodGet, "/zone-record", false, http.StatusOK), menu)
	plain, err := New(&fixture{}, WithCriteria(newResultsCriteria()))
	if err != nil {
		t.Fatal(err)
	}
	op := withOperator(plain, "op@example.com")
	rejectText(t, request(t, op, http.MethodGet, "/criteria", false, http.StatusOK), "규칙 기록", "/zone-record")
	request(t, op, http.MethodGet, "/zone-record", false, http.StatusNotFound)
	request(t, op, http.MethodGet, "/zone-record/BTCUSDT/20261223T060000Z", false, http.StatusNotFound)
}

// A closed trade whose touch hour the exchange never served is listed, counted
// and not described as never touched.
func TestZoneRecordWithoutATouchHour(t *testing.T) {
	record := zoneRecordOf("BTCUSDT", 0, "", zonev1.ExitBreakeven, "")
	record.Outcome.TouchOpen = nil
	h := zoneRecordHandler(t, &memZoneRecords{records: []zonerecord.Record{record}})
	requireText(t, request(t, h, http.MethodGet, "/zone-record", false, http.StatusOK), "<strong>1/50</strong>")
	for _, group := range zoneRecordGroups {
		request(t, h, http.MethodGet, "/zone-record?group="+string(group), false, http.StatusOK)
	}
	body := request(t, h, http.MethodGet, zoneRecordPath(record), false, http.StatusOK)
	rejectText(t, body, "닿지 않아", "임시 값")
	requireText(t, body, "시간봉이 빠져, 있는 시간봉으로 계산한 목표입니다.")
}

// A fill with no stored touch hour, or a stored touch hour after the hour of
// the first fill, says the target came from the hours that exist. Stored
// values and the notice for a zone without a fill stay as they are.
func TestZoneRecordTouchHourNotice(t *testing.T) {
	const notice = "시간봉이 빠져, 있는 시간봉으로 계산한 목표입니다."
	missing := zoneRecordOf("BTCUSDT", 0, "", zonev1.ExitBreakeven, "")
	missing.Outcome.TouchOpen = nil
	late := zoneRecordOf("BTCUSDT", 0, "", zonev1.ExitBreakeven, "")
	later := late.Outcome.TouchOpen.Add(time.Hour)
	late.Outcome.TouchOpen = &later
	closed := zoneRecordOf("BTCUSDT", 0, "", zonev1.ExitBreakeven, "")
	unfilled := zoneRecordOf("ETHUSDT", 1, zonev1.Unfilled, "", "")
	for _, c := range []struct {
		name string
		rec  zonerecord.Record
		want bool
	}{
		{"fill without a touch hour", missing, true},
		{"fill before the stored touch hour", late, true},
		{"fill in the touch hour", closed, false},
		{"zone without a fill", unfilled, false},
	} {
		h := zoneRecordHandler(t, &memZoneRecords{records: []zonerecord.Record{c.rec}})
		body := request(t, h, http.MethodGet, zoneRecordPath(c.rec), false, http.StatusOK)
		if got := strings.Contains(body, notice); got != c.want {
			t.Errorf("%s: notice shown %v, want %v", c.name, got, c.want)
		}
		requireText(t, body, "<dt>1차 목표</dt><dd>110</dd>", "<dt>손익비</dt><dd>2.14</dd>")
		if c.name == "zone without a fill" {
			requireText(t, body, "가격이 구역에 닿지 않아 1차 목표와 손익비는 마지막으로 잡았던 임시 값입니다.")
		}
	}
}

// catchUpRecords lets a run commit when the page reads its one moment.
type catchUpRecords struct {
	memZoneRecords
	commit func(*memZoneRecords)
}

func (c *catchUpRecords) catchUp() {
	if c.commit != nil {
		c.commit(&c.memZoneRecords)
		c.commit = nil
	}
}

func (c *catchUpRecords) ReadZoneRecordList(ctx context.Context, rule string) ([]zonerecord.Record, map[string]time.Time, error) {
	c.catchUp()
	return c.memZoneRecords.ReadZoneRecordList(ctx, rule)
}

// A scan shown on the page never covers a zone the verdict did not see.
func TestZoneRecordRunCommitsBetweenTheReads(t *testing.T) {
	now := zoneRecordStart.Add(3000 * time.Hour)
	zoneRecordFreeze(t, now)
	store := &catchUpRecords{}
	for i := range zonerecord.SampleSize {
		store.records = append(store.records, zoneRecordOf("BTCUSDT", 30*i, "", zonev1.ExitBreakeven, ""))
	}
	store.scans = map[string]time.Time{"ETHUSDT": now.Add(-5 * time.Hour)}
	store.commit = func(m *memZoneRecords) {
		m.records = append(m.records, zoneRecordOf("ETHUSDT", 0, "", "", ""))
		m.scans = map[string]time.Time{"ETHUSDT": now}
	}
	h, err := New(&fixture{}, WithZoneRecord(store))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, withOperator(h, "op@example.com"), http.MethodGet, "/zone-record", false, http.StatusOK)
	line := regexp.MustCompile(`<dt>ETHUSDT</dt><dd>[^\n]*</dd>`).FindString(body)
	if line == "" || !strings.Contains(line, practiceTime(now)+"까지") {
		t.Errorf("ETHUSDT line %q", line)
	}
	for _, stale := range []string{"본 적 없음", "기록이 멈춤"} {
		if strings.Contains(line, stale) {
			t.Errorf("ETHUSDT line %q: %s", line, stale)
		}
	}
	if store.commit != nil || strings.Contains(body, "판정:") {
		t.Errorf("the commit or a verdict beside an unresolved zone (commit pending %v)", store.commit != nil)
	}
}

// zoneRecordWideStore holds long prices and enough records for a next page.
func zoneRecordWideStore() *memZoneRecords {
	store := zoneRecordEndStore()
	for i := range 55 {
		store.records = append(store.records, zoneRecordOf(zonerecord.Symbols()[i%6], 10+i, "", zonev1.ExitT1Expiry, ""))
	}
	wide := &store.records[0]
	wide.Top, wide.Mid, wide.Bottom = "123456.789012345", "123000.000000015", "122543.210987685"
	wide.Average, wide.Stop = "122886.802746", "119999.123456789"
	wide.Risk = new(big.Rat).Sub(zoneRecordRatOf(wide.Average), zoneRecordRatOf(wide.Stop)).FloatString(9)
	wide.Outcome.Executions[0].Reason = "an_unknown_reason_code_that_has_no_korean_label_at_all"
	return store
}

func zoneRecordRatOf(text string) *big.Rat {
	n, _ := new(big.Rat).SetString(text)
	return n
}

// Acceptance 8: neither page scrolls sideways at phone or desktop width.
func TestZoneRecordPagesFitPhoneAndDesktop(t *testing.T) {
	chrome := testBrowser(t)
	store := zoneRecordWideStore()
	h := zoneRecordHandler(t, store)
	const probe = `
window.addEventListener('load', () => {
  const root = document.documentElement;
  const right = Math.max(...Array.from(document.querySelectorAll('header *, main *'), e => e.getBoundingClientRect().right));
  root.dataset.zoneRecord = [window.innerWidth, root.scrollWidth - root.clientWidth, right <= root.clientWidth + 1].join(',');
});`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/zone-record-probe.js" {
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(probe))
			return
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		for key, values := range rec.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write([]byte(strings.Replace(rec.Body.String(), "<head>", `<head><script src="/zone-record-probe.js"></script>`, 1)))
	}))
	defer server.Close()
	for _, size := range []struct{ width, height int }{{390, 844}, {1440, 900}} {
		for _, path := range []string{"/zone-record", zoneRecordPath(store.records[0])} {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			cmd := exec.CommandContext(ctx, chrome, "--headless", "--no-first-run", "--disable-gpu",
				"--user-data-dir="+filepath.Join(t.TempDir(), "chrome"), fmt.Sprintf("--window-size=%d,%d", size.width, size.height),
				"--virtual-time-budget=6000", "--dump-dom", server.URL+path)
			dom, err := cmd.Output()
			cancel()
			if err != nil {
				t.Fatalf("headless browser: %v", err)
			}
			got := regexp.MustCompile(`data-zone-record="([^"]+)"`).FindSubmatch(dom)
			// A desktop window can be a scrollbar narrower than asked.
			want := regexp.MustCompile(fmt.Sprintf(`^%d,0,true$`, size.width))
			if size.width > 500 {
				want = regexp.MustCompile(`^1[34]\d\d,0,true$`)
			}
			if len(got) != 2 || !want.Match(got[1]) {
				t.Errorf("%s at %d px: width, sideways overflow, everything inside = %q", path, size.width, got)
			}
		}
	}
}
