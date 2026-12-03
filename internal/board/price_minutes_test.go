package board

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type storedBarsFunc func(context.Context, *at.GetBarsParams) (at.Result, error)

func (f storedBarsFunc) GetBars(ctx context.Context, params *at.GetBarsParams) (at.Result, error) {
	return f(ctx, params)
}

func TestSymbolLatestFirstOpenRefreshAndAuthFailure(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/trading/api/research-minutes/latest" || r.URL.Query().Get("venue") != "KRX" {
			t.Errorf("unexpected AT request %s", r.URL)
		}
		const bar = `{"venue":"KRX","session":"KRX_REGULAR","source":"KIS","market_time":"2026-11-30T05:00:00Z","first_received_at":"2026-11-30T05:01:01Z","read_at":"2026-11-30T05:12:02Z","close":"164600"}`
		switch calls.Add(1) {
		case 1:
			fmt.Fprintf(w, `{"quote_status":"ok","bars_status":"partial","bars":[%s],"minute_read":{"state":"partial","remaining_range":{"from":"2026-11-30T05:01:00Z","to":"2026-11-30T05:08:00Z"},"request_id":"minute-1","request_state":"queued"},"provider_calls":1}`, bar)
		case 2:
			fmt.Fprintf(w, `{"quote_status":"ok","bars_status":"ok","bars":[%s],"minute_read":{"state":"complete"},"provider_calls":0}`, bar)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer upstream.Close()
	client, err := at.NewMinuteRequests(upstream.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "066570"}}
	handler, err := New(&fixture{run: run}, WithPriceMinutes(client, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	request(t, handler, http.MethodGet, "/?market=kr&run="+run.ID, false, http.StatusOK)
	if calls.Load() != 0 {
		t.Fatal("board list called latest")
	}
	path := "/symbol?market=kr&run=" + run.ID + "&symbol=066570"
	partial := request(t, handler, http.MethodGet, path, false, http.StatusOK)
	requireText(t, partial, "부분 수신", "164600", "남은 범위", "queued", "minute-1", "KRX_REGULAR", "KIS", "14:01:01", "14:12:02")
	complete := request(t, handler, http.MethodGet, path, false, http.StatusOK)
	requireText(t, complete, "조회 범위 완료", "164600")
	rejectText(t, complete, "남은 범위", "queued")
	authFailure := request(t, handler, http.MethodGet, path, false, http.StatusOK)
	requireText(t, authFailure, "인증 실패")
	rejectText(t, authFailure, "데이터 없음 확인")
}

func TestSymbolRetrospectiveCutoffAndReadError(t *testing.T) {
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "066570"}}
	var fail bool
	stored := storedBarsFunc(func(_ context.Context, params *at.GetBarsParams) (at.Result, error) {
		if fail {
			return nil, &at.CallError{Code: at.ErrorCodeUpstreamUnavailable}
		}
		if params.Symbol != "066570" || params.Tf != "1m" || params.From.String() != "2026-11-30" {
			t.Fatalf("unexpected params %+v", params)
		}
		return at.Result{"data": []at.BarRow{
			{Time: run.CutoffAt.Add(-2 * time.Minute), FirstReceivedAt: &run.CutoffAt, ClosePrice: ptrString("164600")},
			{Time: run.CutoffAt.Add(-time.Minute), FirstReceivedAt: &run.StoredAt, ClosePrice: ptrString("164700")},
			{Time: run.CutoffAt, FirstReceivedAt: &run.StoredAt, ClosePrice: ptrString("164800")},
			{Time: run.CutoffAt.Add(-3 * time.Minute), ClosePrice: ptrString("164900")},
		}}, nil
	})
	run.StoredAt = run.CutoffAt.Add(2 * time.Minute)
	handler, err := New(&fixture{run: run}, WithPriceMinutes(nil, nil, stored))
	if err != nil {
		t.Fatal(err)
	}
	path := "/symbol?market=kr&run=" + run.ID + "&symbol=066570&price_mode=retro"
	body := request(t, handler, http.MethodGet, path, false, http.StatusOK)
	requireText(t, body, "164600", "사후 복원 · 점수 미반영</h3><ul>\n<li>164700", "수신 시각 미확인 1개")
	rejectText(t, body, "164800", "164900")
	fail = true
	body = request(t, handler, http.MethodGet, path, false, http.StatusOK)
	requireText(t, body, "제공처 오류")
	rejectText(t, body, "컷오프 전 수신이 확인된 분봉 없음")
}

func ptrString(value string) *string { return &value }
