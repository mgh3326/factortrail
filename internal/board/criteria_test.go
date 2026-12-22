package board

import (
	"context"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type boardCriteriaMemory struct {
	drafts []predictions.CriterionDraft
	latest []predictions.CriterionVersion
}

func (m *boardCriteriaMemory) ListCriteria(context.Context) ([]predictions.CriterionVersion, error) {
	return m.latest, nil
}

func (m *boardCriteriaMemory) SaveCriterion(_ context.Context, d predictions.CriterionDraft) (predictions.CriterionVersion, error) {
	if err := d.Validate(); err != nil {
		return predictions.CriterionVersion{}, err
	}
	m.drafts = append(m.drafts, d)
	return predictions.CriterionVersion{CriterionDraft: d, Version: 1}, nil
}

func TestCriteriaPageAndPracticePrefill(t *testing.T) {
	mem := &boardCriteriaMemory{latest: []predictions.CriterionVersion{{
		CriterionDraft: predictions.CriterionDraft{Key: "binance-fakeout", Concept: "fakeout", Markets: []string{"binance"},
			MockAccount: "binance_spot_demo", State: "active"}, Version: 3,
	}}}
	practice := &practiceMemory{rows: []predictions.PracticeRow{{
		OwnerEmail: "op@example.com", Market: "binance", Symbol: "BTCUSDT", TF: "1h", Kind: "fakeout",
	}}}
	h, err := New(nil, WithCriteria(mem), WithChartPractice(practice))
	if err != nil {
		t.Fatal(err)
	}
	op := withOperator(h, "op@example.com")
	page := request(t, op, http.MethodGet, "/criteria", false, http.StatusOK)
	requireText(t, page, "binance-fakeout", "<td>3</td>", "<td>fakeout</td>", "binance", "binance_spot_demo", "active")
	records := request(t, op, http.MethodGet, "/risk-reward-record", false, http.StatusOK)
	path := "/criteria/new?concept=fakeout&market=binance&symbol=BTCUSDT&tf=1h"
	requireText(t, records, strings.ReplaceAll(path, "&", "&amp;"), "이 기록으로 기준 만들기")
	form := request(t, op, http.MethodGet, path, false, http.StatusOK)
	requireText(t, form, "<option selected>fakeout</option>", "<option selected>binance</option>",
		`name="symbols" required value="BTCUSDT"`, `name="tf" required value="1h"`, `method="post" action="/criteria/new"`)
	request(t, h, http.MethodGet, path, false, http.StatusUnauthorized)
	w := postChart(op, "/criteria", url.Values{}, false, sameOriginHeader)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("write to listing returned %d", w.Code)
	}
}

func TestCriterionFormRequiresOperatorAndSameOrigin(t *testing.T) {
	mem := &boardCriteriaMemory{}
	h, err := New(nil, WithCriteria(mem))
	if err != nil {
		t.Fatal(err)
	}
	values := url.Values{
		"key": {"kr-fakeout"}, "concept": {"fakeout"}, "market": {"kr"}, "symbols": {"005930, 000660"}, "tf": {"1h, 1d"},
		"entry_rule": {"close_back_inside"}, "stop_rule": {"beyond_extreme"}, "target_kind": {"r_multiple"}, "r_multiples": {"1, 2"},
		"risk_kind": {"fraction"}, "risk_value": {"0.01"}, "mock_account": {"kiwoom_mock"}, "state": {"draft"},
		"direction": {"both"}, "max_bars_between": {"12"},
	}
	for _, tc := range []struct {
		name, email, service, origin string
		want                         int
	}{
		{"anonymous", "", "", sameOriginHeader, http.StatusUnauthorized},
		{"service token", "", "automation", sameOriginHeader, http.StatusUnauthorized},
		{"no origin", "op@example.com", "", "", http.StatusForbidden},
		{"cross-origin", "op@example.com", "", "https://outside.example", http.StatusForbidden},
		{"operator same-origin", "op@example.com", "", sameOriginHeader, http.StatusSeeOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/criteria/new", strings.NewReader(values.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("X-Service", tc.service)
			w := httptest.NewRecorder()
			withOperator(h, tc.email).ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("POST = %d, want %d: %s", w.Code, tc.want, w.Body.String())
			}
			if tc.want == http.StatusSeeOther && w.Header().Get("Location") != "/criteria" {
				t.Errorf("unexpected redirect %q", w.Header().Get("Location"))
			}
		})
	}
	if len(mem.drafts) != 1 {
		t.Fatalf("saved %d drafts, want 1", len(mem.drafts))
	}
	draft := mem.drafts[0]
	if len(draft.WatchedSymbols["kr"]) != 2 || len(draft.Timeframes) != 2 || draft.Conditions.MaxBarsBetween == nil ||
		*draft.Conditions.MaxBarsBetween != 12 || draft.Risk.Value != 0.01 {
		t.Fatalf("saved form fields = %+v", draft)
	}
	values.Set("mock_account", "alpaca_paper")
	w := postChart(withOperator(h, "op@example.com"), "/criteria/new", values, false, sameOriginHeader)
	if w.Code != http.StatusUnprocessableEntity || len(mem.drafts) != 1 {
		t.Fatalf("mismatched account POST = %d, drafts=%d", w.Code, len(mem.drafts))
	}
	requireText(t, w.Body.String(), "시장에 맞는 모의 계좌를 선택하세요.", `value="kr-fakeout"`)
}

func TestCriterionFormExecutionRulesRoundTrip(t *testing.T) {
	mem := &boardCriteriaMemory{}
	h, err := New(nil, WithCriteria(mem))
	if err != nil {
		t.Fatal(err)
	}
	op := withOperator(h, "op@example.com")
	form := request(t, op, http.MethodGet, "/criteria/new", false, http.StatusOK)
	requireText(t, form, "롱 전용", "숏 주문을 지원하지 않습니다", "손절가 첫 체결", "손절가 너머에서 봉 마감", "ATR(14)")
	values := url.Values{
		"key": {"kr-fakeout"}, "concept": {"fakeout"}, "market": {"kr"}, "symbols": {"005930"}, "tf": {"1h"},
		"entry_rule": {"limit_at_level"}, "stop_rule": {"box_edge"}, "target_kind": {"opposite_level"},
		"risk_kind": {"fraction"}, "risk_value": {"0.01"}, "mock_account": {"kiwoom_mock"}, "state": {"active"},
		"stop_trigger": {"close"}, "stop_buffer_kind": {"atr"}, "stop_buffer_value": {"1.5"},
		"partial":           {"half_at_t1_then_stop_to_entry"},
		"ladder_position_1": {"top"}, "ladder_weight_1": {"0.25"},
		"ladder_position_2": {"mid"}, "ladder_weight_2": {"0.25"},
		"ladder_position_3": {"bottom"}, "ladder_weight_3": {"0.5"},
	}
	values.Set("allowed_structures", "  박스 상단 , box edge, descending  triangle  ")
	note := strings.Repeat("한", 1333)
	values.Set("note", note)
	for i := 0; i < 40; i++ {
		values.Set("allowed_structures", values.Get("allowed_structures")+", "+strings.Repeat("구", 23)+strconv.Itoa(i))
	}
	if len(values.Encode()) <= 16<<10 {
		t.Fatal("fixture must exceed the old wire limit")
	}
	w := postChart(op, "/criteria/new", values, false, sameOriginHeader)
	if w.Code != http.StatusSeeOther || len(mem.drafts) != 1 {
		t.Fatalf("valid form POST = %d, drafts=%d", w.Code, len(mem.drafts))
	}
	d := mem.drafts[0]
	if d.Note != note || len(d.Conditions.AllowedStructures) != 43 ||
		!slices.Equal(d.Conditions.AllowedStructures[:3], []string{"박스 상단", "box edge", "descending  triangle"}) ||
		d.StopTrigger != "close" || d.StopBuffer != (predictions.CriterionStopBuffer{Kind: "atr", Value: 1.5}) ||
		d.Partial != "half_at_t1_then_stop_to_entry" || !slices.Equal(d.EntryLadder, []predictions.CriterionEntryLevel{
		{Position: "top", Weight: .25}, {Position: "mid", Weight: .25}, {Position: "bottom", Weight: .5},
	}) {
		t.Fatalf("saved form fields = %+v", d)
	}
	mem.latest = []predictions.CriterionVersion{{CriterionDraft: d, Version: 1}}
	page := request(t, op, http.MethodGet, "/criteria", false, http.StatusOK)
	requireText(t, page, "아무 작업도 하지 않습니다", "향후 모의 실행기가 이 버전을 사용할 수", "현재 이 기준을 읽는 실행기는 없습니다",
		"에만 전송되며 실계좌에는 전송되지 않습니다", "close", "atr 1.5", "half_at_t1_then_stop_to_entry", "bottom · 0.5")
	values.Set("note", note+"한")
	w = postChart(op, "/criteria/new", values, false, sameOriginHeader)
	if w.Code != http.StatusUnprocessableEntity || len(mem.drafts) != 1 {
		t.Fatalf("oversized decoded note POST = %d, drafts=%d", w.Code, len(mem.drafts))
	}
	requireText(t, w.Body.String(), `value="close" selected`, `<option selected>atr</option>`,
		`name="stop_buffer_value" inputmode="decimal" value="1.5"`,
		`value="half_at_t1_then_stop_to_entry" selected`, `<option selected>bottom</option>`, `name="ladder_weight_3" inputmode="decimal" value="0.5"`)
	values.Set("note", strings.Repeat("한", 7500))
	w = postChart(op, "/criteria/new", values, false, sameOriginHeader)
	if w.Code != http.StatusBadRequest || len(mem.drafts) != 1 {
		t.Fatalf("oversized encoded request POST = %d, drafts=%d", w.Code, len(mem.drafts))
	}
}

func TestCriterionFormLearningVocabulary(t *testing.T) {
	mem := &boardCriteriaMemory{}
	h, err := New(nil, WithCriteria(mem))
	if err != nil {
		t.Fatal(err)
	}
	op := withOperator(h, "op@example.com")
	form := request(t, op, http.MethodGet, "/criteria/new", false, http.StatusOK)
	anchors := []string{"neckline", "breakout_level", "pattern_low", "pattern_high"}
	for _, value := range append([]string{"channel", "double", "trap", "breakout_touch", "close_beyond", "projection"}, anchors...) {
		// One option to pick and one Korean help line for each new value.
		requireText(t, form, "<option>"+value+"</option>", `<p class="muted"><code>`+value+`</code>: `)
	}

	values := url.Values{
		"key": {"kr-cup"}, "concept": {"cup_handle"}, "market": {"kr"}, "symbols": {"005930"}, "tf": {"1d"},
		"entry_rule": {"breakout_touch"}, "stop_rule": {"box_edge"}, "target_kind": {"projection"},
		"projection_multiples": {"0.5, 1"}, "projection_anchor": {"neckline"},
		"risk_kind": {"fraction"}, "risk_value": {"0.01"}, "mock_account": {"kiwoom_mock"}, "state": {"draft"},
	}
	post := func(change url.Values, want int) string {
		t.Helper()
		sent := url.Values{}
		for _, source := range []url.Values{values, change} {
			for key, value := range source {
				sent[key] = value
			}
		}
		saved := len(mem.drafts)
		w := postChart(op, "/criteria/new", sent, false, sameOriginHeader)
		if w.Code != want {
			t.Fatalf("POST %v = %d, want %d: %s", change, w.Code, want, w.Body.String())
		}
		if added := len(mem.drafts) - saved; (want == http.StatusSeeOther) != (added == 1) {
			t.Fatalf("POST %v saved %d drafts", change, added)
		}
		return w.Body.String()
	}
	for _, concept := range []string{"channel", "double", "trap"} {
		post(url.Values{"concept": {concept}}, http.StatusSeeOther)
		if got := mem.drafts[len(mem.drafts)-1].Concept; got != concept {
			t.Fatalf("saved concept %q, want %q", got, concept)
		}
	}
	for _, rule := range []string{"breakout_touch", "close_beyond"} {
		post(url.Values{"entry_rule": {rule}}, http.StatusSeeOther)
		if got := mem.drafts[len(mem.drafts)-1].EntryRule; got != rule {
			t.Fatalf("saved entry rule %q, want %q", got, rule)
		}
		body := post(url.Values{"entry_rule": {rule}, "ladder_position_1": {"top"}, "ladder_weight_1": {"1"}},
			http.StatusUnprocessableEntity)
		requireText(t, body, "분할 진입은 limit_at_level에서만 사용합니다.", "<option selected>"+rule+"</option>")
	}
	for _, anchor := range anchors {
		post(url.Values{"projection_anchor": {anchor}}, http.StatusSeeOther)
		got := mem.drafts[len(mem.drafts)-1].Targets
		if got.Kind != "projection" || got.Anchor != anchor || !slices.Equal(got.Multiples, []float64{.5, 1}) || got.RMultiples != nil {
			t.Fatalf("saved targets %+v", got)
		}
	}
	for _, change := range []url.Values{
		{"projection_anchor": {""}},
		{"projection_multiples": {""}},
		{"projection_multiples": {"half"}},
		{"projection_multiples": {"6"}},
		{"projection_multiples": {"1, 2, 3, 4, 5"}},
		{"target_kind": {"r_multiple"}, "r_multiples": {"1"}},
	} {
		body := post(change, http.StatusUnprocessableEntity)
		requireText(t, body, "진입·손절·목표 규칙을 확인하세요.")
	}
	body := post(url.Values{"projection_multiples": {"9"}}, http.StatusUnprocessableEntity)
	requireText(t, body, "<option selected>projection</option>", "<option selected>neckline</option>",
		`name="projection_multiples" value="9"`)
}

func TestCriteriaTableKeepsRulesInsideTheirRow(t *testing.T) {
	version := func(key, trigger string) predictions.CriterionVersion {
		return predictions.CriterionVersion{CriterionDraft: predictions.CriterionDraft{Key: key, Concept: "fakeout",
			Markets: []string{"kr"}, MockAccount: "kiwoom_mock", State: "draft", StopTrigger: trigger}, Version: 1}
	}
	mem := &boardCriteriaMemory{latest: []predictions.CriterionVersion{version("kr-first", "touch"), version("kr-second", "close")}}
	h, err := New(nil, WithCriteria(mem))
	if err != nil {
		t.Fatal(err)
	}
	page := request(t, withOperator(h, "op@example.com"), http.MethodGet, "/criteria", false, http.StatusOK)
	_, body, found := strings.Cut(page, "<tbody>")
	body, _, closed := strings.Cut(body, "</tbody>")
	if !found || !closed {
		t.Fatalf("no table body in %s", page)
	}
	type cell struct {
		XMLName xml.Name
		Inner   string `xml:",innerxml"`
	}
	var table struct {
		Rows []struct {
			Cells []cell `xml:",any"`
		} `xml:"tr"`
		Other []cell `xml:",any"`
	}
	// A stray end tag or an unclosed row makes this fail.
	if err := xml.Unmarshal([]byte("<tbody>"+body+"</tbody>"), &table); err != nil {
		t.Fatalf("table body: %v", err)
	}
	if len(table.Rows) != 2 || len(table.Other) != 0 {
		t.Fatalf("rows = %d, cells outside a row = %d; want 2 and 0", len(table.Rows), len(table.Other))
	}
	for i, want := range []struct{ key, trigger string }{{"kr-first", "touch"}, {"kr-second", "close"}} {
		cells := table.Rows[i].Cells
		if len(cells) != 7 {
			t.Fatalf("%s: %d cells, want 7", want.key, len(cells))
		}
		if cells[0].XMLName.Local != "th" || cells[0].Inner != want.key {
			t.Errorf("row %d key cell = %q, want %q", i, cells[0].Inner, want.key)
		}
		if rules := cells[6].Inner; !strings.Contains(rules, "실행 규칙 보기") || !strings.Contains(rules, "<dd>"+want.trigger+"</dd>") {
			t.Errorf("%s rules cell = %s", want.key, rules)
		}
	}
}

func TestCriterionFormEmptyChoicesSaveDefaults(t *testing.T) {
	mem := &boardCriteriaMemory{}
	h, err := New(nil, WithCriteria(mem))
	if err != nil {
		t.Fatal(err)
	}
	values := url.Values{
		"key": {"kr-fakeout"}, "concept": {"fakeout"}, "market": {"kr"}, "symbols": {"005930"}, "tf": {"1h"},
		"entry_rule": {"limit_at_level"}, "stop_rule": {"box_edge"}, "target_kind": {"opposite_level"},
		"risk_kind": {"fraction"}, "risk_value": {"0.01"}, "mock_account": {"kiwoom_mock"}, "state": {"draft"},
		"stop_trigger": {""}, "stop_buffer_kind": {""}, "stop_buffer_value": {""}, "partial": {""},
		"ladder_position_1": {""}, "ladder_weight_1": {""},
	}
	w := postChart(withOperator(h, "op@example.com"), "/criteria/new", values, false, sameOriginHeader)
	if w.Code != http.StatusSeeOther || len(mem.drafts) != 1 {
		t.Fatalf("form POST = %d, drafts=%d: %s", w.Code, len(mem.drafts), w.Body.String())
	}
	d := mem.drafts[0]
	if d.StopTrigger != "touch" || d.StopBuffer != (predictions.CriterionStopBuffer{Kind: "none"}) ||
		d.Partial != "none" || d.EntryLadder != nil {
		t.Fatalf("saved rules = %+v", d)
	}
}
