package board

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// Exercise the real read client and board handler together using the hk 8600
// API projection of runs, events and candidate-scoring rows.
func TestSignalsTab(t *testing.T) {
	nowFunc = func() time.Time { return time.Date(2026, 12, 9, 15, 0, 0, 0, kst) }
	t.Cleanup(func() { nowFunc = time.Now })
	const run = `"run":{"run_id":12,"session_date":"2026-12-07",
		"input_basis_at":"2026-12-07T20:00:00+09:00","last_good_receipt_at":"2026-12-07T20:05:00+09:00",
		"counts":{"universe":9,"inputs":{"session_coverage":"1.0000"},
			"high52":{"checked":7,"signaled":{"near":1,"breakout":1},"undeterminable":{"insufficient_history":2}},
			"vol":{"checked":9,"signaled":{"surge":0,"breakout":0},"undeterminable":{}},
			"rs":{"checked":8,"signaled":{"leader":1},"undeterminable":{"invalid_bar":1}}}}`
	const events = `[
		{"symbol":"005930","name":"<삼성전자>","signal":"high52","stage":"near",
			"first_captured_at":"2026-12-08T07:35:00+09:00",
			"values":{"close":"97500.00","high_window":"100000.00","pct":"-2.5000"},
			"candidate":{"in_latest_run":true}},
		{"symbol":"000660","name":null,"signal":"high52","stage":"breakout",
			"first_captured_at":"2026-12-08T07:35:00+09:00",
			"values":{"close":"512000.00"},"candidate":{"in_latest_run":false}}
	]`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/trading/api/kr-signals" ||
			r.Header.Get("X-Candidate-Scoring-Read-Token") != "fixture-token" ||
			r.URL.Query().Get("limit") != "100" {
			t.Errorf("unexpected signal request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		q := r.URL.Query()
		day := q.Get("date")
		if day == "2026-12-06" {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"detail":"fixture database role permission denied"}`)
			return
		}
		fmt.Fprintf(w, `{"schema_version":"kr-signals/v1","session_date":%q,`, day)
		if q.Get("basis") == "provisional" && day == "2026-12-08" {
			fmt.Fprint(w, `"basis":"provisional","evaluated_minute":"2026-12-08T10:00:00+09:00","total":2,"signals":[
				{"symbol":"005930","venue":"KRX","status":"hit","stage":"surge","reason":null,
					"bar_minute":"2026-12-08T09:59:00+09:00","first_received_at":"2026-12-08T09:59:30+09:00"},
				{"symbol":"005930","venue":"NTX","status":"not_evaluable","stage":null,"reason":"missing_session_bar"}
			]}`)
			return
		}
		if q.Get("basis") == "provisional" && day == "2026-12-05" {
			fmt.Fprint(w, `"basis":"provisional","evaluated_minute":null,"total":0,"signals":[]}`)
			return
		}
		if day != "2026-12-07" {
			fmt.Fprint(w, `"run":null,"candidate_scoring_run":null,"signals":[],"total":0}`)
			return
		}
		fmt.Fprint(w, run)
		switch q.Get("signal") {
		case "vol":
			fmt.Fprint(w, `,"candidate_scoring_run":null,"signals":[],"total":0}`)
		case "rs":
			fmt.Fprint(w, `,"candidate_scoring_run":null,"signals":[
				{"symbol":"000660","signal":"rs","stage":"leader","first_captured_at":"2026-12-08T07:35:00+09:00",
					"values":{"percentile":98,"returns":{"3":"4.00"}},"candidate":{"in_latest_run":false}}
			],"total":101}`)
		default:
			fmt.Fprint(w, `,"candidate_scoring_run":{"run_id":"fixture","cutoff_at":"2026-12-09T04:00:00Z"},"signals":`, events, `,"total":2}`)
		}
	}))
	t.Cleanup(upstream.Close)
	client, err := at.NewScoring(upstream.URL, "fixture-token")
	if err != nil {
		t.Fatal(err)
	}
	fixtureRun := testRun("kr")
	h, err := New(&fixture{run: fixtureRun}, WithSignals(client), withTestLatest(fixtureRun))
	if err != nil {
		t.Fatal(err)
	}
	t.Run("latest confirmed run and stock links", func(t *testing.T) {
		body := request(t, h, "GET", "/signals", false, 200)
		requireText(t, body, `aria-current="page">신호`, "확정 일봉 신호 · 2026-12-07",
			"2026-12-07 20:00 KST · 1일 전", "세션 마지막 수신 2026-12-07 20:05 KST",
			"최신 후보 점수 컷오프 2026-12-09 13:00 KST", "있음</td>", "없음</td>", "신고가 근접",
			"최고가 대비(%) -2.5000", "2026-12-08 07:35 KST", "&lt;삼성전자&gt;",
			"symbol=005930", "잠정 신호는 장중 집계 연동 후 표시됩니다.")
		rejectText(t, body, "<h2>잠정", "<삼성전자>")
	})
	t.Run("evaluated versus undeterminable", func(t *testing.T) {
		body := request(t, h, "GET", "/signals?signal_date=2026-12-07", false, 200)
		requireText(t, body, "<td>2종목</td><td>7종목</td>", "일봉 이력 부족 2종목", "유효하지 않은 일봉 1종목")
	})
	t.Run("zero matches with a completed evaluation", func(t *testing.T) {
		body := request(t, h, "GET", "/signals?signal_date=2026-12-07&signal=vol", false, 200)
		requireText(t, body, "이 조건에 해당하는 저장 신호가 없습니다.", "<td>0종목</td><td>9종목</td>")
		rejectText(t, body, "확정 신호 회차가 없습니다", "005930")
	})
	t.Run("no run for an explicit date", func(t *testing.T) {
		body := request(t, h, "GET", "/signals?signal_date=2026-12-08", false, 200)
		requireText(t, body, "선택한 날짜에 확정 신호 회차가 없습니다.")
		rejectText(t, body, `id="confirmed-signals"`)
	})
	t.Run("provisional results stay separate from confirmed daily results", func(t *testing.T) {
		body := request(t, h, "GET", "/signals?signal_date=2026-12-08", false, 200)
		requireText(t, body, `id="provisional-signals"`, "거래량 급증 평가 기준 2026-12-08 10:00 KST",
			"KRX", "NTX", "판정 불가 · 분봉 누락", "2026-12-08 09:59 KST", "symbol=005930")
		rejectText(t, body, `id="confirmed-signals"`, "잠정 신호는 장중 집계 연동 후 표시됩니다.")
	})
	t.Run("deployed provisional endpoint without evaluations", func(t *testing.T) {
		body := request(t, h, "GET", "/signals?signal_date=2026-12-05", false, 200)
		requireText(t, body, "2026-12-05 장중 잠정 평가 자료가 없습니다.")
		rejectText(t, body, `id="provisional-signals"`)
	})
	t.Run("permission denial is not an empty signal", func(t *testing.T) {
		body := request(t, h, "GET", "/signals?signal_date=2026-12-06", false, 200)
		requireText(t, body, "AT 신호 읽기 권한이 없습니다.")
		rejectText(t, body, "저장 신호가 없습니다", "permission denied", `id="confirmed-signals"`)
	})
	t.Run("filters survive tab switches and pagination", func(t *testing.T) {
		body := request(t, h, "GET", "/signals?signal_date=2026-12-07&signal=rs&run="+runID, false, 200)
		requireText(t, body, `<option value="rs" selected>`, "3개월 4.00", "최신 후보 점수 회차 없음", "미확인</td>",
			"/?board=buy&amp;market=kr&amp;run="+runID+"&amp;signal=rs&amp;signal_date=2026-12-07",
			"/signals?market=kr&amp;offset=100&amp;run="+runID+"&amp;signal=rs&amp;signal_date=2026-12-07")
		body = request(t, h, "GET", "/?market=kr&run="+runID+"&signal_date=2026-12-07&signal=rs", false, 200)
		requireText(t, body, "/signals?market=kr&amp;run="+runID+"&amp;signal=rs&amp;signal_date=2026-12-07")
	})
}
