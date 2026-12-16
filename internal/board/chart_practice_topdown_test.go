package board

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type topDownMemory struct {
	practiceMemory
	plans []predictions.TopDownPracticeRow
}

func (m *topDownMemory) InsertTopDownPractice(_ context.Context, row predictions.TopDownPracticeRow) error {
	row.ID, row.SavedAt = int64(len(m.plans)+1), nowFunc()
	m.plans = append(m.plans, row)
	return nil
}

func (m *topDownMemory) ListTopDownPractice(_ context.Context, owner, market, symbol string) ([]predictions.TopDownPracticeRow, error) {
	var rows []predictions.TopDownPracticeRow
	for i := len(m.plans) - 1; i >= 0; i-- {
		row := m.plans[i]
		if row.OwnerEmail == owner && row.Market == market && row.Symbol == symbol {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func topDownTestHandler(t *testing.T) (http.Handler, *topDownMemory, string) {
	t.Helper()
	trigger := topDownTriggerBar()
	candles := map[string][][]any{}
	for _, tf := range []string{"1h", "4h", "1d"} {
		step := chartMarketStep("binance", tf)
		at := trigger.At.Truncate(step)
		for i := -14; i < 5; i++ {
			start := at.Add(time.Duration(i) * step)
			o, h, l, c := "101", "102", "100", "101"
			switch {
			case tf == "1h" && i == 1:
				h, l = "106", "98"
			case i > 0 || (i == 0 && tf != "1h"):
				h = "9999"
			}
			candles[tf] = append(candles[tf], []any{start.UnixMilli(), o, h, l, c, "12", start.Add(step).UnixMilli() - 1})
		}
	}
	reader := binancepublic.NewWithTransport(roundTrip(func(r *http.Request) (*http.Response, error) {
		raw, err := json.Marshal(candles[r.URL.Query().Get("interval")])
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	}))
	nowFunc = func() time.Time { return trigger.End.Add(3 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	mem := &topDownMemory{}
	h, err := New(&fixture{}, WithBinance(&fakeBinance{klines: reader}), WithChartPractice(mem))
	if err != nil {
		t.Fatal(err)
	}
	q := url.Values{"td_htf": {"1d"}, "td_zone_tf": {"4h"}, "td_trigger_tf": {"1h"},
		"start": {trigger.End.In(kst).Format(practiceDateTime)}}
	return h, mem, topDownURL("binance", "BTCUSDT", "1h", "start") + "&" + q.Encode()
}

func postTopDown(t *testing.T, h http.Handler, action string, values url.Values, status int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, action, strings.NewReader(values.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://"+r.Host)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s returned %d, want %d: %.3500s", action, w.Code, status, w.Body.String())
	}
	return w
}

func topDownFormAction(t *testing.T, body string) string {
	t.Helper()
	match := regexp.MustCompile(`class="chart-pos-form top-down-form" method="post" action="([^"]+)"`).FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatal("top-down form not found")
	}
	return html.UnescapeString(match[1])
}

func TestTopDownPracticeChartAndJournal(t *testing.T) {
	raw, mem, start := topDownTestHandler(t)
	h := withOperator(raw, "OP@example.com")
	live := request(t, h, http.MethodGet, chartLink("binance", "BTCUSDT", "4h"), false, http.StatusOK)
	setup := request(t, h, http.MethodGet, practicePageLink(t, live, "하향식 연습"), false, http.StatusOK)
	requireText(t, setup, `name="td_htf"`, `name="td_zone_tf"`, `<option selected>4h</option>`, `name="td_trigger_tf"`, "연습 기록")
	for _, wrong := range []string{
		strings.Replace(start, "td_htf=1d", "td_htf=1w", 1),
		strings.Replace(start, "td_zone_tf=4h", "td_zone_tf=1h", 1),
		strings.Replace(start, "td_trigger_tf=1h", "td_trigger_tf=1d", 1),
	} {
		page := request(t, h, http.MethodGet, wrong, false, http.StatusUnprocessableEntity)
		rejectText(t, page, "chart-data")
	}

	assertCutoff := func(body, tf string, last time.Time) {
		t.Helper()
		rejectText(t, body, "9999", "data-data-url", "관찰 결과")
		d := chartJSON(t, body)
		if d.TF != tf || d.LastT != last.Unix() {
			t.Fatalf("replay tf=%s last=%v, want %s %v", d.TF, time.Unix(d.LastT, 0), tf, last)
		}
		for _, b := range d.Bars {
			if b.T > last.Unix() {
				t.Errorf("future bar leaked: %+v", b)
			}
		}
	}
	trigger := topDownTriggerBar()
	trendPage := request(t, h, http.MethodGet, start, false, http.StatusOK)
	requireText(t, trendPage, "1. 상위 추세", `name="td_htf_trend"`)
	assertCutoff(trendPage, "1d", trigger.At.Truncate(24*time.Hour).Add(-24*time.Hour))
	trendAction := topDownFormAction(t, trendPage)
	invalidTrend := postTopDown(t, h, trendAction, url.Values{"td_htf_trend": {"flat"}}, http.StatusUnprocessableEntity)
	requireText(t, invalidTrend.Body.String(), "상위 추세를 고르세요.")
	values := validTopDownValues()
	values.Set("td_htf_trend", "range")
	zonePage := postTopDown(t, h, trendAction, values, http.StatusOK).Body.String()
	requireText(t, zonePage, "2. 중간 구간", `name="td_zone_start_t"`)
	assertCutoff(zonePage, "4h", trigger.At.Add(-4*time.Hour))

	zoneAction := topDownFormAction(t, zonePage)
	values.Set("td_zone_end_t", practiceBarTime(trigger))
	badZone := postTopDown(t, h, zoneAction, values, http.StatusUnprocessableEntity).Body.String()
	requireText(t, badZone, "두 꼭짓점")
	assertCutoff(badZone, "4h", trigger.At.Add(-4*time.Hour))
	values.Set("td_zone_end_t", strconv.FormatInt(trigger.At.Add(-4*time.Hour).Unix(), 10))

	triggerPage := postTopDown(t, h, zoneAction, values, http.StatusOK).Body.String()
	requireText(t, triggerPage, "3. 하위 신호와 계획", `name="td_trigger_mark"`, "100–102", "겹친 근거")
	assertCutoff(triggerPage, "1h", trigger.At)

	saveAction := topDownFormAction(t, triggerPage)
	values.Set("td_target", "103")
	values.Set("td_target2", "105")
	values.Add("td_evidence", "other")
	values.Set("td_evidence_other", "시험용 근거")
	unmarked := postTopDown(t, h, saveAction, values, http.StatusUnprocessableEntity).Body.String()
	requireText(t, unmarked, "1.5R 미만", "손익분기 승률 50%", "손익분기 승률 33.333333%")
	assertCutoff(unmarked, "1h", trigger.At)
	if len(mem.plans) != 0 {
		t.Fatal("saved without marking trigger")
	}

	values.Set("td_trigger_mark", practiceBarTime(trigger))
	saved := postTopDown(t, h, saveAction, values, http.StatusSeeOther)
	if len(mem.plans) != 1 || len(mem.plans[0].Evidence) != 3 || mem.plans[0].OwnerEmail != "op@example.com" ||
		mem.plans[0].EvidenceOther != "시험용 근거" || mem.plans[0].Note != "계획 메모" || !mem.plans[0].TriggerAt.Equal(trigger.At) {
		t.Fatalf("saved plan = %+v", mem.plans)
	}
	journal := saved.Header().Get("Location")
	result := request(t, h, http.MethodGet, journal, false, http.StatusOK)
	requireText(t, result, "3개", "시험용 근거", "계획 메모", "판단 횡보 · 감지 횡보", "일치", "1차 103 (1R)",
		"같은 봉에서 순서 불명", "체결 101", "-1.00R", `data-top-down-trigger="`+practiceBarTime(trigger)+`"`)
	if last := chartJSON(t, result).LastT; last <= trigger.At.Unix() {
		t.Fatalf("post-submit result chart is still truncated at %d", last)
	}
	other := request(t, withOperator(raw, "other@example.com"), http.MethodGet, journal, false, http.StatusOK)
	requireText(t, other, "저장한 하향식 연습이 없습니다.")
	rejectText(t, other, "계획 메모", "chart-data")
}

func TestTopDownLiveRiskRewardPreview(t *testing.T) {
	h, _, _ := topDownTestHandler(t)
	values := validTopDownValues()
	values.Set("market", "binance")
	values.Set("td_target", "103")
	values.Set("td_target2", "105")
	page := postTopDown(t, h, "/symbol/chart/risk-reward", values, http.StatusOK).Body.String()
	requireText(t, page, `class="chart-note chart-line-err">1차 목표 · 1R · 손익분기 승률 50% · 1.5R 미만`,
		`class="chart-note">2차 목표 · 2R · 손익분기 승률 33.333333%`)
}

func TestTopDownRiskPreviewKeepsValidFirstTargetDuringEditing(t *testing.T) {
	rows := topDownRiskPreview("binance", "bull", "101", "99", "103", ".")
	if len(rows) != 1 || rows[0].Number != 1 || !rows[0].Low {
		t.Fatalf("expected first target while second is incomplete: %+v", rows)
	}
	if rows := topDownRiskPreview("binance", "", "101", "99", "103", ""); len(rows) != 0 {
		t.Fatalf("preview assumed an unselected direction: %+v", rows)
	}
}
