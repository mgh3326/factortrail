package board

import (
	"context"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/positionsim"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func TestRRRecordPageRendersLoginTradesSummariesAndLegacyCount(t *testing.T) {
	h, mem, _ := practiceHandler(t)
	mem.legacy = 2
	mem.rows = []predictions.PracticeRow{
		{OwnerEmail: "op@example.com", Market: "upbit", Symbol: "KRW-BTC", TF: "1h", Kind: "fvg", RRSide: "long",
			RREntry: "11", RRStop: "10", RRTarget: "13", Deadline: 4, CursorAt: practiceBase},
		{OwnerEmail: "other@example.com", Market: "kr", Symbol: "005930", TF: "1d", Kind: "order_block", RRSide: "long",
			RREntry: "100", RRStop: "90", RRTarget: "120", CursorAt: practiceBase},
	}
	page := request(t, h, http.MethodGet, "/risk-reward-record", false, http.StatusOK)
	for _, want := range []string{
		"내 손익비 기록", "이전 연습 기록 2건(손익비 계산 불가)", "FVG", "KRW-BTC", "목표", "2</td>",
		"100%", "평균 이익 R", "기대값 R", "계획 R:R", "비용 차감 R:R", "33.333333%",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page missing %q: %s", want, page)
		}
	}
	if strings.Contains(page, "005930") || !strings.Contains(page, "실현 R</th>") {
		t.Fatal("page leaked another login's practice row or omitted realized R")
	}
}

func TestRRRecordEmptySummariesStayEmpty(t *testing.T) {
	page := rrRecordPage{}
	page.summarize()
	if len(page.BySetup) != 0 || len(page.ByMarket) != 0 || len(page.ByTF) != 0 {
		t.Fatalf("empty summaries = %+v / %+v / %+v", page.BySetup, page.ByMarket, page.ByTF)
	}
}

func TestRRRecordSummaryUsesExactRBeforeDisplayRounding(t *testing.T) {
	page := rrRecordPage{Records: []rrRecordItem{{Setup: "수동", Market: "upbit", TF: "1h", Realised: "0", exactRealised: mustRat(t, "1/3000000")}}}
	page.summarize()
	if len(page.BySetup) != 1 || page.BySetup[0].Stats.WinRate.Cmp(big.NewRat(1, 1)) != 0 || page.BySetup[0].Stats.Expectancy.Sign() <= 0 {
		t.Fatalf("small positive exact R was lost: %+v", page.BySetup)
	}
}

func TestRRRecordOutcomeHonoursDeadlineAndCandleContinuity(t *testing.T) {
	base := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return base.Add(10 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	bar := func(hour int, high string) chartseries.Bar {
		at := base.Add(time.Duration(hour) * time.Hour)
		return chartseries.Bar{Row: chartseries.Row{At: at, Venue: "upbit", Open: "10", High: high, Low: "9", Close: "10"}, End: at.Add(time.Hour), Complete: true}
	}
	row := predictions.PracticeRow{Market: "upbit", Symbol: "KRW-BTC", TF: "1h", RRSide: "long", RREntry: "10", RRStop: "5", RRTarget: "50", Deadline: 2, CursorAt: base}
	t.Run("after deadline remains open", func(t *testing.T) {
		s := server{chart: practiceChartSource{bar(0, "11"), bar(1, "12"), bar(2, "13"), bar(3, "60")}}
		status, _ := rrPracticeOutcome(s, httptest.NewRequest(http.MethodGet, "/", nil), row)
		if status != "진행 중" {
			t.Fatalf("outcome after deadline = %q bars=%+v", status, s.practiceHistory(context.Background(), row, nowFunc()))
		}
	})
	t.Run("gap hides later target", func(t *testing.T) {
		s := server{chart: practiceChartSource{bar(0, "11"), bar(1, "12"), bar(3, "60")}}
		status, _ := rrPracticeOutcome(s, httptest.NewRequest(http.MethodGet, "/", nil), row)
		if status != "자료 부족" {
			t.Fatalf("outcome after gap = %q", status)
		}
	})
}

func mustRat(t *testing.T, value string) *big.Rat {
	t.Helper()
	r, ok := new(big.Rat).SetString(value)
	if !ok {
		t.Fatalf("invalid rational %q", value)
	}
	return r
}

func TestRRRecordPreferencesAreLoginScopedAndRendered(t *testing.T) {
	h, mem, _ := practiceHandler(t)
	form := url.Values{"risk_percent": {"2"}, "account_value": {"1000"}}
	req := httptest.NewRequest(http.MethodPost, "/risk-reward-record", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || mem.preferences["op@example.com"].RiskPercent != "2" || mem.preferences["op@example.com"].AccountValue != "1000" {
		t.Fatalf("save status=%d preferences=%+v", rec.Code, mem.preferences)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("Referrer-Policy = %q", got)
	}
	page := rec.Body.String()
	if !strings.Contains(page, `name="account_value" inputmode="decimal" value="1000"`) ||
		!strings.Contains(page, `name="risk_percent" inputmode="decimal" value="2"`) {
		t.Fatalf("saved preferences not rendered: %s", page)
	}
	if mem.preferences["other@example.com"].AccountValue != "" {
		t.Fatal("preference was shared with another login")
	}
}

func TestRRRecordCountsClosedVirtualPositionWithInitialRisk(t *testing.T) {
	page := rrRecordPage{Preference: predictions.RRRecordPreference{RiskPercent: "1", AccountValue: "1000"}}
	page.addPosition(positionsim.Result{Status: positionsim.StatusClosed, AvgEntry: "100", InitialStop: "90",
		Realised: positionsim.PnL{R: "3/2"}}, []predictions.PositionEventRow{
		{PositionID: 41, ID: 41, Type: predictions.EventOpen, Actor: "op@example.com", ChartMarket: "upbit", Symbol: "UPBIT:BTCKRW", TF: "1h", Side: "long"},
		{PositionID: 41, ID: 42, Type: predictions.EventTargetSet, Price: "120"},
	}, page.Preference)
	page.summarize()
	if len(page.Records) != 1 {
		t.Fatalf("virtual trade count = %d", len(page.Records))
	}
	item := page.Records[0]
	if item.Realised != "1.5" || item.Planned != "2" || item.BreakEven != "33.333333%" || item.Quantity == "" || len(page.BySetup) != 1 {
		t.Fatalf("virtual trade = %+v groups=%+v", item, page.BySetup)
	}
}
