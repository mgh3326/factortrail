package board

import (
	"context"
	"encoding/json"
	"html"
	"strings"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// swingFake answers KRSwingSignals with a fixed day or error and records the
// dates it was asked for.
type swingFake struct {
	signals at.KRSwingSignals
	err     error
	days    []string
}

func (f *swingFake) KRSwingSignals(_ context.Context, date string) (at.KRSwingSignals, error) {
	f.days = append(f.days, date)
	return f.signals, f.err
}

func swingStr(v string) *string { return &v }

func swingBool(v bool) *bool { return &v }

// swingDay is a synthetic trading day: SYN001 is a completed group A signal
// with D+1, D+5 (unfilled) and first-touch results; SYN002 is an observing
// display-only group B signal. SYN003 is another symbol on the same day.
func swingDay() at.KRSwingSignals {
	capture := time.Date(2026, 11, 30, 9, 6, 12, 0, kst)
	enterable := time.Date(2026, 12, 1, 9, 0, 0, 0, kst)
	return at.KRSwingSignals{
		SchemaVersion: "kr-swing-signals/v1",
		SessionDate:   "2026-11-30",
		Signals: []at.KRSwingSignal{
			{
				Symbol: "SYN001", Group: "A", Close: "10500", Status: "completed",
				SessionDate: "2026-11-30", CaptureSource: "krx_official_daily",
				Conditions: at.KRSwingConditions{
					Breakout: swingBool(true), Aligned: swingBool(true), ValueOK: swingBool(true),
					PriorHigh: swingStr("10200"), SMA20: swingStr("9800"), SMA60: swingStr("9500"),
					SMA120: swingStr("9100"), MedianValueKRW: swingStr("4000000000"),
				},
				CaptureTime: capture, FirstEnterableAt: enterable,
				Outcomes: []at.KRSwingOutcome{
					{Kind: "first_touch", Horizon: 20, FillStatus: "filled", EntryPrice: swingStr("10550"),
						MFE: swingStr("0.12"), MAE: swingStr("-0.02"), TouchResult: swingStr("target"), TouchSession: swingStr("2026-12-14")},
					{Kind: "horizon", Horizon: 5, FillStatus: "unfilled_gap", ExitSession: nil},
					{Kind: "horizon", Horizon: 1, FillStatus: "filled", EntryPrice: swingStr("10550"), EntrySession: swingStr("2026-12-01"), ExitSession: swingStr("2026-12-01"),
						NetReturn: swingStr("0.0121"), MFE: swingStr("0.03"), MAE: swingStr("-0.01")},
				},
			},
			{
				Symbol: "SYN002", Group: "B", Close: "5000", Status: "observing", DisplayOnly: true,
				Conditions: at.KRSwingConditions{
					Breakout: swingBool(true), ValueOK: swingBool(false), PriorHigh: swingStr("4900"),
				},
				CaptureTime: capture, FirstEnterableAt: enterable,
			},
			{
				Symbol: "SYN003", Group: "C", Close: "7000", Status: "observing",
				Conditions: at.KRSwingConditions{Breakout: swingBool(false)}, CaptureTime: capture, FirstEnterableAt: enterable,
			},
		},
	}
}

// swingPage renders the symbol page and returns its text with HTML entities
// decoded, so "+" in a return reads as written (the template escapes it).
func swingPage(t *testing.T, src *swingFake, market, symbol string, opts ...Option) string {
	t.Helper()
	run := testRun(market)
	run.Symbol = symbol
	run.Boards["buy"] = []at.ScoringRow{{Symbol: symbol}}
	h, err := New(&fixture{run: run}, append([]Option{WithSwing(src)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return html.UnescapeString(request(t, h, "GET", "/symbol?detail=retro&market="+market+"&run="+runID+"&symbol="+symbol, false, 200))
}

func TestSwingLateCaptureObservingSignalIsNotEnterable(t *testing.T) {
	signals := swingDay()
	if err := json.Unmarshal([]byte(`{"capture_after_open":true}`), &signals.Signals[1].Conditions); err != nil {
		t.Fatal(err)
	}
	signals.Signals[1].Outcomes = []at.KRSwingOutcome{
		{Kind: "horizon", Horizon: 1, FillStatus: "unfilled_gap"},
	}
	body := swingPage(t, &swingFake{signals: signals}, "kr", "SYN002")
	requireText(t, body,
		`data-group="B"`,
		"그룹 B · 돌파만 · 진입 불가",
		"포착 2026-11-30 09:06 KST · 진입 시각 지남 · 종가가 다음 개장(2026-12-01 09:00 KST) 뒤에 확정되어 진입과 결과가 없습니다",
		"정배열 · 미확인",
		"거래대금 · 미통과",
		"표시 검수용 · D+1 · 그룹 B · 갭 상한 초과로 미체결",
	)
	rejectText(t, body, "첫 진입 가능", "관찰 중")
}

func TestSwingCaptureAfterOpenFalseNullAndAbsentKeepTodayDisplay(t *testing.T) {
	for _, tc := range []struct {
		name       string
		conditions string
	}{
		{"false", `{"capture_after_open":false}`},
		{"null", `{"capture_after_open":null}`},
		{"absent", `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signals := swingDay()
			if err := json.Unmarshal([]byte(tc.conditions), &signals.Signals[1].Conditions); err != nil {
				t.Fatal(err)
			}
			body := swingPage(t, &swingFake{signals: signals}, "kr", "SYN002")
			requireText(t, body,
				"그룹 B · 돌파만 · 관찰 중",
				"포착 2026-11-30 09:06 KST · 첫 진입 가능 2026-12-01 09:00 KST",
				"정배열 · 미확인",
				"거래대금 · 미통과",
			)
			rejectText(t, body, "진입 불가", "진입 시각 지남")
		})
	}
}

func TestSwingCaptureAfterOpenTrueCompletedSignalKeepsCompletedDisplay(t *testing.T) {
	signals := swingDay()
	if err := json.Unmarshal([]byte(`{"capture_after_open":true}`), &signals.Signals[0].Conditions); err != nil {
		t.Fatal(err)
	}
	body := swingPage(t, &swingFake{signals: signals}, "kr", "SYN001")
	requireText(t, body,
		"그룹 A · 전체 규칙 · 완료",
		"포착 2026-11-30 09:06 KST · 첫 진입 가능 2026-12-01 09:00 KST",
	)
	rejectText(t, body, "진입 불가", "진입 시각 지남")
}

func TestSwingTimelineOrdersHorizonsAcrossSignalsThenTouches(t *testing.T) {
	capture := time.Date(2026, 11, 30, 9, 6, 12, 0, kst)
	enterable := time.Date(2026, 12, 1, 9, 0, 0, 0, kst)
	conditions := at.KRSwingConditions{
		Breakout: swingBool(true), Aligned: swingBool(true), ValueOK: swingBool(true),
		PriorHigh: swingStr("10200"), SMA20: swingStr("9800"), SMA60: swingStr("9500"),
		SMA120: swingStr("9100"), MedianValueKRW: swingStr("4000000000"),
	}
	mk := func(group string) at.KRSwingSignal {
		return at.KRSwingSignal{
			Symbol: "SYN001", Group: group, Close: "10500", Status: "observing",
			SessionDate: "2026-11-30", CaptureSource: "krx_official_daily", Conditions: conditions,
			CaptureTime: capture, FirstEnterableAt: enterable,
			Outcomes: []at.KRSwingOutcome{
				{Kind: "first_touch", Horizon: 20, FillStatus: "filled", TouchResult: swingStr("target"),
					MFE: swingStr("0.10"), MAE: swingStr("-0.01"), TouchSession: swingStr("2026-12-14")},
				{Kind: "horizon", Horizon: 5, FillStatus: "unfilled_gap"},
				{Kind: "horizon", Horizon: 1, FillStatus: "unfilled_gap"},
			},
		}
	}
	signals := at.KRSwingSignals{
		SchemaVersion: "kr-swing-signals/v1", SessionDate: "2026-11-30",
		Signals: []at.KRSwingSignal{mk("A"), mk("B")},
	}
	body := swingPage(t, &swingFake{signals: signals}, "kr", "SYN001")
	order := []string{
		"D+1 · 그룹 A", "D+1 · 그룹 B",
		"D+5 · 그룹 A", "D+5 · 그룹 B",
		"목표·손절 · 그룹 A", "목표·손절 · 그룹 B",
	}
	prev := -1
	for _, text := range order {
		pos := strings.Index(body, text)
		if pos < 0 {
			t.Fatalf("timeline missing %q", text)
		}
		if pos <= prev {
			t.Errorf("timeline entry %q at %d must follow the previous entry at %d", text, pos, prev)
		}
		prev = pos
	}
}

func TestSwingMarkerShowsGroupTimesConditionsAndOutcomes(t *testing.T) {
	src := &swingFake{signals: swingDay()}
	body := swingPage(t, src, "kr", "SYN001")
	if len(src.days) != 1 || src.days[0] != "2026-11-30" {
		t.Fatalf("swing asked for %v, want the trading day 2026-11-30", src.days)
	}
	requireText(t, body,
		"스윙 신호 · 읽기 전용 · 2026-11-30",
		`data-group="A"`,
		"그룹 A · 전체 규칙 · 완료",
		"포착 2026-11-30 09:06 KST",
		"첫 진입 가능 2026-12-01 09:00 KST",
		"돌파 · 통과 · 2026-11-30 KRX 정규장 종가 10500 · 출처 krx_official_daily · 직전 200세션 고가 10200",
		"정배열 · 통과 · SMA20 9800 · SMA60 9500 · SMA120 9100",
		"거래대금 · 통과 · 20세션 중앙값 4000000000 원",
		`data-kind="outcome"><strong>2026-12-01</strong> D+1 · 그룹 A · 진입가 10550 (2026-12-01 정규장 시가 · 출처 AT 스윙 결과) · 순수익률 +1.21% · 최대 상승 +3.00% · 최대 하락 -1.00%`,
		"D+5 · 그룹 A · 갭 상한 초과로 미체결",
		"목표·손절 · 그룹 A · 목표가 먼저 닿음 · 최대 상승 +12.00% · 최대 하락 -2.00%",
	)
	rejectText(t, body, "표시 검수용")
	if strings.Index(body, "D+1 · 그룹 A") > strings.Index(body, "D+5 · 그룹 A") ||
		strings.Index(body, "D+5 · 그룹 A") > strings.Index(body, "목표·손절 · 그룹 A") {
		t.Error("outcome entries must read D+1, D+5, then the touch result")
	}
	if strings.Contains(body, `data-group="B"`) || strings.Contains(body, `data-group="C"`) {
		t.Error("another symbol's swing rows must not show on this page")
	}
}

func TestSwingMarkerLabelsDisplayOnlySymbolsAndObservingSignals(t *testing.T) {
	src := &swingFake{signals: swingDay()}
	body := swingPage(t, src, "kr", "SYN002")
	requireText(t, body,
		`data-group="B"`, `data-display-only="true"`, `<span class="flag">표시 검수용</span>`,
		"그룹 B · 돌파만 · 관찰 중",
		"정배열 · 미확인",
		"거래대금 · 미통과",
	)
	rejectText(t, body, `data-kind="outcome"`)
}

func TestSwingDisplayOnlyLabelReachesTheTimeline(t *testing.T) {
	signals := swingDay()
	signals.Signals[1].Outcomes = []at.KRSwingOutcome{
		{Kind: "horizon", Horizon: 1, FillStatus: "unfilled_gap"},
	}
	body := swingPage(t, &swingFake{signals: signals}, "kr", "SYN002")
	requireText(t, body, "표시 검수용 · D+1 · 그룹 B · 갭 상한 초과로 미체결")
}

func TestSwingUnauthorizedIsShownAsUnavailableNotAsNoSignal(t *testing.T) {
	for _, code := range []at.ErrorCode{at.ErrorCodeAuthInvalid, at.ErrorCodeAuthMissing} {
		src := &swingFake{err: &at.CallError{Code: code, Status: 401}}
		body := swingPage(t, src, "kr", "SYN001")
		requireText(t, body,
			"스윙 신호 · 읽기 전용 · 2026-11-30",
			"AT 인증 또는 권한 실패로 스윙 신호를 확인할 수 없습니다. 신호가 없다는 뜻이 아닙니다.",
		)
		rejectText(t, body, `data-group=`, "AT에서 스윙 신호를 불러올 수 없어")
	}
}

func TestSwingUpstreamFailureIsShownAsUnavailable(t *testing.T) {
	src := &swingFake{err: &at.CallError{Code: at.ErrorCodeUpstreamUnavailable, Status: 503}}
	body := swingPage(t, src, "kr", "SYN001")
	requireText(t, body, "AT에서 스윙 신호를 불러올 수 없어 확인할 수 없습니다. 신호가 없다는 뜻이 아닙니다.")
	rejectText(t, body, `data-group=`)
}

func TestSwingEmptyDayAndUnknownSymbolShowNoBlock(t *testing.T) {
	for name, signals := range map[string]at.KRSwingSignals{
		"empty day":     {SchemaVersion: "kr-swing-signals/v1", SessionDate: "2026-11-30", Signals: []at.KRSwingSignal{}},
		"other symbols": {SchemaVersion: "kr-swing-signals/v1", SessionDate: "2026-11-30", Signals: swingDay().Signals[2:]},
	} {
		t.Run(name, func(t *testing.T) {
			body := swingPage(t, &swingFake{signals: signals}, "kr", "SYN001")
			rejectText(t, body, "스윙 신호", "AT에서 스윙", "AT 인증")
		})
	}
}

func TestSwingIsOnlyAskedForKRSymbols(t *testing.T) {
	src := &swingFake{signals: swingDay()}
	swingPage(t, src, "us", "SYN001")
	if len(src.days) != 0 {
		t.Fatalf("non-kr page asked AT for swing rows on %v", src.days)
	}
}

func TestSwingWithoutSourceLeavesThePageUnchanged(t *testing.T) {
	run := testRun("kr")
	run.Symbol = "SYN001"
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "SYN001"}}
	h, err := New(&fixture{run: run})
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/symbol?detail=retro&market=kr&run="+runID+"&symbol=SYN001", false, 200)
	rejectText(t, body, "스윙 신호")
}

func TestSwingOutcomesJoinTheMoversTimeline(t *testing.T) {
	src := &swingFake{signals: swingDay()}
	body := swingPage(t, src, "kr", "SYN001", WithMovers(moverFake{}))
	requireText(t, body, `data-kind="outcome"`, "D+1 · 그룹 A", "발견 → 판단 시간축 · 2026-11-30")
}

func TestSwingOutcomesAreLeftOutUntilAStoredOutcomeExists(t *testing.T) {
	signals := swingDay()
	signals.Signals[0].Outcomes = nil
	body := swingPage(t, &swingFake{signals: signals}, "kr", "SYN001")
	requireText(t, body, "그룹 A · 전체 규칙 · 완료")
	rejectText(t, body, `data-kind="outcome"`)
}
