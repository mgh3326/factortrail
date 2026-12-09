package board

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type SignalsSource interface {
	KRSignals(ctx context.Context, day, signal string, offset int) (autotrader.KRSignalPage, error)
	KRProvisionalSignals(ctx context.Context, day string, offset int) (*autotrader.KRProvisionalPage, error)
}

func WithSignals(source SignalsSource) Option {
	return func(s *server) { s.signals = source }
}

type signalSummary struct {
	Name             string
	Checked, Matched int
	Unavailable      map[string]int
}

type signalRow struct {
	autotrader.KRSignalRow
	URL, Reason string
}

type signalsPage struct {
	Market, RunID, Day, Filter          string
	Screens, Markets                    []link
	Problem, Basis, Receipt, ScoreBasis string
	Run                                 bool
	Summaries                           []signalSummary
	Rows                                []signalRow
	Prev, Next                          string
	Provisional                         *provisionalSignalsView
	ProvisionalNote                     string
}

type provisionalSignalsView struct {
	Basis, Prev, Next string
	Rows              []provisionalSignalRow
}

type provisionalSignalRow struct {
	autotrader.KRProvisionalRow
	URL, Outcome string
}

var signalNames = map[string]string{"high52": "52주 신고가", "vol": "거래량 급증", "rs": "상대강도"}

var signalLabels = map[string]string{
	"near": "신고가 근접", "breakout": "신고가 돌파", "surge": "거래량 급증", "leader": "상대강도 상위",
	"insufficient_history": "일봉 이력 부족", "missing_session_bar": "세션 일봉 누락", "unsettled_bar": "미확정 일봉",
	"official_close_conflict": "공식 종가 불일치", "invalid_bar": "유효하지 않은 일봉", "halted_suspect": "거래정지 의심", "trading_suspended": "거래정지",
	"delisted": "상장폐지", "no_volume": "거래량 없음",
	"close": "종가", "close_source": "종가 출처", "high_window": "기간 최고가", "pct": "최고가 대비(%)",
	"days_since_high": "최고가 이후 세션 수", "window_sessions": "조회 세션 수",
	"volume": "거래량", "avg_volume": "평균 거래량", "ratio": "평균 대비 배수", "near_high": "당일 고가 근접",
	"new_high": "신고가 경신", "prior_high": "직전 기간 고가", "baseline_sessions": "평균 산정 세션 수",
	"blend": "가중 수익률", "returns": "기간별 수익률", "percentile": "백분위", "universe": "비교 종목 수",
}

func signalLabel(key string) string {
	if value := signalLabels[key]; value != "" {
		return value
	}
	return key
}

func signalsURL(market, runID, day, filter string, offset int) string {
	q := url.Values{"market": {market}}
	for key, value := range map[string]string{"run": runID, "signal_date": day, "signal": filter} {
		if value != "" {
			q.Set(key, value)
		}
	}
	if offset > 0 {
		q.Set("offset", strconv.Itoa(offset))
	}
	return "/signals?" + q.Encode()
}

func (s server) signalsPage(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	p := signalsPage{Market: q.Get("market"), RunID: q.Get("run"), Day: q.Get("signal_date"), Filter: q.Get("signal")}
	if p.Market == "" {
		p.Market = "kr"
	}
	now := nowFunc()
	_, dayErr := time.ParseInLocation(time.DateOnly, p.Day, kst)
	offset, offsetOK := signalOffset(q.Get("offset"))
	provisionalOffset, provisionalOffsetOK := signalOffset(q.Get("provisional_offset"))
	if err != nil || !autotrader.ValidMarket(p.Market) ||
		(p.RunID != "" && !autotrader.ValidRunID(p.RunID)) ||
		(p.Day != "" && (dayErr != nil || p.Day > now.In(kst).Format(time.DateOnly))) ||
		(p.Filter != "" && signalNames[p.Filter] == "") ||
		!offsetOK || !provisionalOffsetOK || (offset > 0 && p.Day == "") {
		http.NotFound(w, r)
		return
	}
	switch {
	case p.Market != "kr":
		p.Problem = "신호는 국내 시장에서 제공합니다."
	case s.signals == nil:
		p.Problem = "신호 자료가 연결되지 않았습니다."
	default:
		provisionalDay := p.Day
		if provisionalDay == "" {
			provisionalDay = now.In(kst).Format(time.DateOnly)
		}
		s.readSignals(r.Context(), &p, now, offset)
		s.readProvisionalSignals(r.Context(), &p, now, provisionalDay, q.Get("signal_date"), offset, provisionalOffset)
	}
	p.Screens = screenLinks(p.Market, p.RunID, "signals", q)
	for _, market := range markets {
		run := ""
		if market == p.Market {
			run = p.RunID
		}
		p.Markets = append(p.Markets, link{Name: label(market), URL: signalsURL(market, run, p.Day, p.Filter, 0), Current: market == p.Market})
	}
	s.render(w, r, "signals-page", p, http.StatusOK)
}

func signalOffset(value string) (int, bool) {
	if value == "" {
		return 0, true
	}
	offset, err := strconv.Atoi(value)
	return offset, err == nil && offset >= 0 && offset%autotrader.KRSignalsPageSize == 0
}

func (s server) readProvisionalSignals(ctx context.Context, p *signalsPage, now time.Time, day, explicitDay string, confirmedOffset, offset int) {
	if p.Filter != "" && p.Filter != "vol" {
		p.ProvisionalNote = "장중 잠정 신호는 거래량 급증만 제공합니다."
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	page, err := s.signals.KRProvisionalSignals(ctx, day, offset)
	switch {
	case err != nil:
		p.ProvisionalNote = "AT에서 잠정 신호 자료를 읽지 못했습니다."
		return
	case page == nil:
		p.ProvisionalNote = "잠정 신호는 장중 집계 연동 후 표시됩니다."
		return
	case page.EvaluatedAt == nil:
		p.ProvisionalNote = day + " 장중 잠정 평가 자료가 없습니다."
		return
	}
	view := &provisionalSignalsView{Basis: date(*page.EvaluatedAt) + " · " + ageAt(*page.EvaluatedAt, now)}
	for _, row := range page.Rows {
		outcome := "판정 미확인"
		switch row.Status {
		case "not_evaluable":
			outcome = "판정 불가 · " + signalLabel(row.Reason)
			if row.Reason == "missing_session_bar" {
				outcome = "판정 불가 · 분봉 누락"
			}
		case "no_signal":
			outcome = "일치 신호 없음"
		case "hit":
			outcome = signalLabel(row.Stage)
			if row.Stage == "breakout" {
				outcome = "거래량 급증과 신고가 돌파"
			}
		}
		view.Rows = append(view.Rows, provisionalSignalRow{KRProvisionalRow: row, URL: symbolURL("kr", row.Symbol, ""), Outcome: outcome})
	}
	// Keep auto-selection in the URL when only the provisional list is paged.
	u, _ := url.Parse(signalsURL(p.Market, p.RunID, explicitDay, p.Filter, confirmedOffset))
	q := u.Query()
	if offset > 0 {
		q.Set("provisional_offset", strconv.Itoa(offset-autotrader.KRSignalsPageSize))
		view.Prev = "/signals?" + q.Encode()
	}
	if page.Total-offset > autotrader.KRSignalsPageSize {
		q.Set("provisional_offset", strconv.Itoa(offset+autotrader.KRSignalsPageSize))
		view.Next = "/signals?" + q.Encode()
	}
	p.Provisional = view
}

func (s server) readSignals(ctx context.Context, p *signalsPage, now time.Time, offset int) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	days := []string{p.Day}
	if p.Day == "" {
		days = nil
		start, _ := time.ParseInLocation(time.DateOnly, industryBoundary(now), kst)
		for i := range 7 {
			days = append(days, start.AddDate(0, 0, -i).Format(time.DateOnly))
		}
	}
	for _, day := range days {
		page, err := s.signals.KRSignals(ctx, day, p.Filter, offset)
		if err != nil {
			var sourceErr *autotrader.CallError
			switch {
			case errors.As(err, &sourceErr) && (sourceErr.Status == http.StatusForbidden || sourceErr.Status == http.StatusUnauthorized):
				p.Problem = "AT 신호 읽기 권한이 없습니다."
			case errors.As(err, &sourceErr) && sourceErr.Status == http.StatusNotFound:
				p.Problem = "AT 신호 읽기 API를 사용할 수 없습니다."
			default:
				p.Problem = "AT에서 신호 자료를 읽지 못했습니다."
			}
			return
		}
		if page.Run != nil {
			p.Day = day
			p.setSignals(page, now, offset)
			return
		}
	}
	p.Problem = "선택한 날짜에 확정 신호 회차가 없습니다."
	if p.Day == "" {
		p.Problem = "최근 7일에 확정 신호 회차가 없습니다."
	}
}

func (p *signalsPage) setSignals(page autotrader.KRSignalPage, now time.Time, offset int) {
	p.Run = true
	p.Basis = "미기록"
	if at := page.Run.InputBasisAt; at != nil {
		p.Basis = date(*at) + " · " + ageAt(*at, now)
	}
	if at := page.Run.LastGoodReceipt; at != nil {
		p.Receipt = date(*at) + " · " + ageAt(*at, now)
	}
	if page.ScoringRun != nil {
		p.ScoreBasis = date(page.ScoringRun.CutoffAt)
	}
	for _, summary := range []struct {
		key   string
		count autotrader.KRSignalCount
	}{{"high52", page.Run.Counts.High52}, {"vol", page.Run.Counts.Vol}, {"rs", page.Run.Counts.RS}} {
		view := signalSummary{Name: signalNames[summary.key], Checked: summary.count.Checked, Unavailable: summary.count.Undeterminable}
		for _, count := range summary.count.Signaled {
			// The latest evaluation gives each stock at most one stage.
			view.Matched += count
		}
		p.Summaries = append(p.Summaries, view)
	}
	for _, row := range page.Rows {
		reason := signalLabel(row.Stage)
		if row.Signal == "vol" && row.Stage == "breakout" {
			reason = "거래량 급증과 신고가 돌파"
		}
		p.Rows = append(p.Rows, signalRow{KRSignalRow: row, URL: symbolURL("kr", row.Symbol, row.Name), Reason: reason})
	}
	if offset >= autotrader.KRSignalsPageSize {
		p.Prev = signalsURL(p.Market, p.RunID, p.Day, p.Filter, offset-autotrader.KRSignalsPageSize)
	}
	if page.Total-offset > autotrader.KRSignalsPageSize {
		p.Next = signalsURL(p.Market, p.RunID, p.Day, p.Filter, offset+autotrader.KRSignalsPageSize)
	}
}

func signalValue(value any) string {
	switch value := value.(type) {
	case bool:
		if value {
			return "예"
		}
		return "아니요"
	case map[string]any:
		var parts []string
		for _, months := range []string{"3", "6", "9", "12"} {
			if v, ok := value[months]; ok {
				parts = append(parts, fmt.Sprintf("%s개월 %v", months, v))
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " · ")
		}
	case nil:
		return "미기록"
	}
	return fmt.Sprint(value)
}
