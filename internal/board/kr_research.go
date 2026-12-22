package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// KRResearchClient is the board's authenticated boundary to AT's KR on-demand APIs.
type KRResearchClient interface {
	MarketSnapshot(context.Context, int) (autotrader.KRMarketSnapshot, error)
	ScreenerPresets(context.Context) (autotrader.KRScreenerCatalog, error)
	ScreenerRuns(context.Context, string, string) (autotrader.KRScreenerRuns, error)
	Grades(context.Context, string) (autotrader.KRGrades, error)
	MarketTemperatures(context.Context, string, string) (autotrader.KRMarketTemperatures, error)
	TechnicalRatings(context.Context, string) (autotrader.KRTechnicalRatings, error)
	RequestRun(context.Context, string, map[string]any) (autotrader.KRRunReceiptList, error)
	RunStatus(context.Context, string) (autotrader.KRRunReceipt, error)
	CaptureBenchmark(context.Context, string, string, string) (autotrader.KRBenchmarkRun, error)
	CompareBenchmark(context.Context, string, string, string) (autotrader.KRBenchmarkComparison, error)
}

type KRSessionCalendar interface {
	IsKRXSession(context.Context, string) (bool, error)
}

func WithKRResearch(client KRResearchClient) Option {
	return func(s *server) { s.krResearch = client }
}

func WithKRSessionCalendar(calendar KRSessionCalendar) Option {
	return func(s *server) { s.krSessionCalendar = calendar }
}

type marketRankRow struct {
	Rank                 int
	Market, Symbol, Name string
	Change, Value, Cap   string
	ChangeNumber         float64
	ValueNumber          float64
	CapNumber            float64
}

type marketSnapshotView struct {
	Rows                          []marketRankRow
	Markets                       []marketCoverageView
	FetchedAt, Source, SnapshotID string
	RowCount                      int
	ReceivedRows                  int
	Error, Partial, Unavailable   bool
	HasStatus                     bool
	Message                       string
}

type marketCoverageView struct {
	Market, Status, Reason string
	RowCount, Received     int
}

func (s server) marketSnapshot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "same-origin")
	if !sameOrigin(r) {
		http.Error(w, "잘못된 요청입니다.", http.StatusForbidden)
		return
	}
	view := marketSnapshotView{}
	if s.krResearch == nil {
		view.Error, view.Message = true, "전 종목 순위 자료가 연결되지 않았습니다."
	} else {
		data, err := s.krResearch.MarketSnapshot(r.Context(), 100)
		if err != nil {
			view.Error, view.Message = true, "전 종목 순위를 가져오지 못했습니다. 잠시 후 다시 시도해 주세요."
		} else {
			view = buildMarketSnapshotView(data)
		}
	}
	s.render(w, r, "market-snapshot-panel", view, http.StatusOK)
}

func buildMarketSnapshotView(data autotrader.KRMarketSnapshot) marketSnapshotView {
	bySymbol := make(map[string]autotrader.KRMarketRankingRow)
	receivedByMarket := make(map[string]map[string]bool)
	for _, rows := range [][]autotrader.KRMarketRankingRow{data.TopGainers, data.TopLosers, data.TopTradingValue} {
		for _, row := range rows {
			bySymbol[row.Symbol] = row
			if receivedByMarket[row.Market] == nil {
				receivedByMarket[row.Market] = map[string]bool{}
			}
			receivedByMarket[row.Market][row.Symbol] = true
		}
	}
	view := marketSnapshotView{FetchedAt: data.PublishedAt.In(kst).Format("2006-01-02 15:04:05 KST"), Source: marketSourceLabel(data.Source), SnapshotID: data.SnapshotID, RowCount: data.RowCount, HasStatus: len(data.MarketStatus) > 0}
	for _, row := range bySymbol {
		change := number(row.ChangeRatePct)
		value := number(row.AccumulatedTradingValueKRW)
		cap := number(row.MarketCapKRW)
		view.Rows = append(view.Rows, marketRankRow{
			Market: marketName(row.Market), Symbol: row.Symbol, Name: row.Name,
			Change: fmt.Sprintf("%+.2f%%", change), ChangeNumber: change,
			Value: wonText(value), ValueNumber: value,
			Cap: wonText(cap), CapNumber: cap,
		})
	}
	view.ReceivedRows = len(view.Rows)
	for _, market := range []string{"KOSPI", "KOSDAQ"} {
		raw, ok := data.MarketStatus[market]
		if !ok {
			continue
		}
		var status struct {
			Status   string `json:"status"`
			RowCount int    `json:"row_count"`
			Reason   string `json:"reason"`
		}
		if json.Unmarshal(raw, &status) != nil {
			continue
		}
		view.Markets = append(view.Markets, marketCoverageView{Market: marketName(market), Status: status.Status, RowCount: status.RowCount, Reason: status.Reason, Received: len(receivedByMarket[market])})
		if status.Status == "partial" || status.Status == "failed" {
			view.Partial = true
		}
	}
	view.Unavailable = len(view.Rows) == 0
	// Highest change rate first; a tie goes to the lower symbol.
	sort.Slice(view.Rows, func(i, j int) bool {
		if view.Rows[i].ChangeNumber != view.Rows[j].ChangeNumber {
			return view.Rows[i].ChangeNumber > view.Rows[j].ChangeNumber
		}
		return view.Rows[i].Symbol < view.Rows[j].Symbol
	})
	for i := range view.Rows {
		view.Rows[i].Rank = i + 1
	}
	return view
}

func marketSourceLabel(source string) string {
	switch source {
	case "naver_market_value":
		return "네이버 금융 시가총액"
	default:
		return source
	}
}

func marketName(market string) string {
	switch market {
	case "KOSPI":
		return "코스피"
	case "KOSDAQ":
		return "코스닥"
	default:
		return market
	}
}

func number(value json.Number) float64 {
	n, _ := strconv.ParseFloat(value.String(), 64)
	return n
}

func wonText(value float64) string {
	if value == 0 {
		return "—"
	}
	return fmt.Sprintf("%s원", groupedInt(value))
}

func groupedInt(value float64) string {
	text := strconv.FormatInt(int64(value), 10)
	if len(text) <= 3 {
		return text
	}
	var b strings.Builder
	for i, r := range text {
		if i > 0 && (len(text)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	return b.String()
}

type krPresetView struct{ ID, Name, Family string }
type krMetricView struct{ Key, Name, Value string }
type krScreenerRowView struct {
	Rank, Symbol, TechnicalRating string
	Metrics                       []krMetricView
}
type krGradeRowView struct {
	Symbol, Sector, Grade, TechnicalRating string
	Points                                 []krMetricView
}
type krTemperatureView struct {
	Date, Composite, LongTrend, ShortTrend, RisingShare, NearHigh, Overheat, Basis string
}
type krAnalysisPage struct {
	Date, Preset, ErrorMessage string
	// SessionNote says how the base session was chosen when AT did not
	// confirm it; ATNotice says a section shows a stored answer (hk 9126).
	SessionNote, ATNotice                                     string
	ScreenerError, GradeError, TemperatureError, RatingsError string
	Presets                                                   []krPresetView
	MetricNames                                               []krMetricView
	ScreenerStatus                                            string
	ScreenerChecked                                           int
	ScreenerPassed                                            int
	NotComputable                                             int
	Cutoff                                                    string
	ScreenerRows                                              []krScreenerRowView
	GradeRunID, GradeCutoff                                   string
	GradeRows                                                 []krGradeRowView
	Temperatures                                              []krTemperatureView
	TechnicalRatings                                          map[string]string
	ShowTechnicalRating                                       bool
	Receipt                                                   *autotrader.KRRunReceipt
	RequestKind                                               string
	Unavailable                                               bool
	BenchmarkProvider, BenchmarkPreset, BenchmarkError        string
	BenchmarkConflict, BenchmarkUnavailable                   string
	Benchmark                                                 *krBenchmarkView

	// ReceiptError says the run ID in the URL could not be read (hk 9881).
	ReceiptError bool
	RunID        string
}

type krBenchmarkDiffView struct{ Symbol, Reason string }
type krBenchmarkView struct {
	Provider, Preset, Basis, Status string
	RunID, Session, FailureReason   string
	Observed, Total                 int
	HasTotal, Truncated             bool
	OverlapAt10, OverlapAll         string
	NotComputable                   bool
	MissingMetrics                  []krMetricView
	OursOnly, TheirsOnly            []krBenchmarkDiffView
}

type krRunWire struct {
	ID                    string `json:"id"`
	Status                string `json:"status"`
	Checked               int    `json:"checked"`
	Passed                int    `json:"passed"`
	UndeterminableSymbols int    `json:"undeterminable_symbols"`
	Cutoff                string `json:"cutoff"`
	Rows                  []struct {
		Rank         int            `json:"rank"`
		Symbol       string         `json:"symbol"`
		MetricValues map[string]any `json:"metric_values"`
	} `json:"rows"`
}

type krGradeWire struct {
	ID     string `json:"id"`
	Cutoff string `json:"cutoff"`
	Rows   []struct {
		Symbol  string         `json:"symbol"`
		Sector  string         `json:"sector"`
		Letters map[string]any `json:"letters"`
		Points  map[string]any `json:"points"`
	} `json:"rows"`
}

var krRunStatusBudget = 2 * time.Second

type krRunStatusResult struct {
	receipt     autotrader.KRRunReceipt
	err         error
	completedAt time.Time
}

func (s server) krAnalysisPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "same-origin")
	// One AT budget for the whole page (hk 9126): sections past it keep their
	// last good answer or show their error, and the page still renders.
	ctx, cancel := withATBudget(r.Context())
	defer cancel()
	page := krAnalysisPage{}
	var statusResult <-chan krRunStatusResult
	var statusDone <-chan struct{}
	var statusCancel context.CancelFunc
	var statusDeadline time.Time
	if id := r.URL.Query().Get("run_id"); id != "" && autotrader.ValidRunID(id) && s.krResearch != nil {
		statusCtx, cancelStatus := context.WithTimeout(r.Context(), krRunStatusBudget)
		statusDeadline, _ = statusCtx.Deadline()
		statusCancel = cancelStatus
		statusDone = statusCtx.Done()
		result := make(chan krRunStatusResult, 1)
		statusResult = result
		go func() {
			receipt, err := s.krResearch.RunStatus(statusCtx, id)
			result <- krRunStatusResult{receipt: receipt, err: err, completedAt: time.Now()}
		}()
	}
	if statusCancel != nil {
		defer statusCancel()
	}
	if value := r.URL.Query().Get("date"); validKRDate(value) {
		page.Date = value
	} else {
		day, note, err := s.latestKRSession(ctx, nowFunc())
		if err != nil {
			page.ErrorMessage = "기준 세션을 확인하지 못했습니다. 날짜를 선택해 주세요."
		} else {
			page.Date, page.SessionNote = day, note
		}
	}
	page.Preset = r.URL.Query().Get("preset")
	if page.Preset == "" {
		page.Preset = "quantus_v2"
	}
	page.BenchmarkProvider = r.URL.Query().Get("benchmark_provider")
	page.BenchmarkPreset = r.URL.Query().Get("benchmark_preset")
	page.BenchmarkError = r.URL.Query().Get("benchmark_error")
	if page.BenchmarkError == "toss" {
		page.BenchmarkUnavailable = "토스 벤치마크 캡처는 준비 중입니다."
	} else if page.BenchmarkError == "capture" {
		page.BenchmarkUnavailable = "벤치마크를 가져오지 못했습니다. 캡처 토큰과 제공자 상태를 확인해 주세요."
	}
	if s.krResearch == nil {
		page.Unavailable = true
		s.render(w, r, "kr-analysis-page", page, http.StatusOK)
		return
	}
	catalog, err := krRead(ctx, s.atReads, &page.ATNotice, "kr:presets", s.krResearch.ScreenerPresets)
	if err != nil {
		page.ErrorMessage = "분석 자료를 불러오지 못했습니다. 잠시 후 다시 시도해 주세요."
	} else {
		for _, preset := range catalog.Presets {
			var id, family string
			if json.Unmarshal(preset["id"], &id) != nil {
				continue
			}
			_ = json.Unmarshal(preset["family"], &family)
			name := id
			if family == "quantus" {
				name = "퀀터스 v2 · " + id
			} else if family == "toss_v1" {
				name = "토스 · " + id
			}
			if id != "" {
				page.Presets = append(page.Presets, krPresetView{ID: id, Name: name, Family: family})
			}
		}
		if !hasPreset(page.Presets, page.Preset) {
			page.Preset = firstPreset(page.Presets)
		}
		if page.Preset != "" && page.Date != "" {
			if runs, readErr := krRead(ctx, s.atReads, &page.ATNotice, "kr:runs:"+page.Preset+":"+page.Date, func(c context.Context) (autotrader.KRScreenerRuns, error) {
				return s.krResearch.ScreenerRuns(c, page.Preset, page.Date)
			}); readErr == nil && len(runs.Runs) > 0 {
				page.readScreenerRun(runs.Runs[0])
			} else if readErr != nil {
				page.ScreenerError = "저장된 스크리너 결과를 불러오지 못했습니다."
			}
		}
		if page.Date != "" {
			if ratings, readErr := krRead(ctx, s.atReads, &page.ATNotice, "kr:ratings:"+page.Date, func(c context.Context) (autotrader.KRTechnicalRatings, error) {
				return s.krResearch.TechnicalRatings(c, page.Date)
			}); readErr == nil {
				page.TechnicalRatings = make(map[string]string, len(ratings.Ratings))
				for _, rating := range ratings.Ratings {
					page.TechnicalRatings[rating.Symbol] = rating.RatingAll.String()
				}
				page.ShowTechnicalRating = len(ratings.Ratings) > 0
			} else {
				page.RatingsError = "기술 평가를 불러오지 못했습니다."
			}
			if grades, readErr := krRead(ctx, s.atReads, &page.ATNotice, "kr:grades:"+page.Date, func(c context.Context) (autotrader.KRGrades, error) {
				return s.krResearch.Grades(c, page.Date)
			}); readErr != nil {
				page.GradeError = "저장된 등급을 불러오지 못했습니다."
			} else if len(grades.Run) > 0 && string(grades.Run) != "null" {
				page.readGradeRun(grades.Run)
			}
			toDay, _ := time.Parse(time.DateOnly, page.Date)
			from := toDay.AddDate(0, 0, -30).Format(time.DateOnly)
			if temps, readErr := krRead(ctx, s.atReads, &page.ATNotice, "kr:temps:"+from+":"+page.Date, func(c context.Context) (autotrader.KRMarketTemperatures, error) {
				return s.krResearch.MarketTemperatures(c, from, page.Date)
			}); readErr == nil {
				page.readTemperatures(temps.Sessions)
			} else {
				page.TemperatureError = "저장된 시장 온도를 불러오지 못했습니다."
			}
			for i := range page.ScreenerRows {
				page.ScreenerRows[i].TechnicalRating = page.TechnicalRatings[page.ScreenerRows[i].Symbol]
			}
			for i := range page.GradeRows {
				page.GradeRows[i].TechnicalRating = page.TechnicalRatings[page.GradeRows[i].Symbol]
			}
		}
		if page.BenchmarkProvider != "" && page.BenchmarkPreset != "" && page.Date != "" {
			if comparison, compareErr := s.krResearch.CompareBenchmark(ctx, page.BenchmarkProvider, page.BenchmarkPreset, page.Date); compareErr == nil {
				page.Benchmark = buildKRBenchmarkView(comparison)
			} else if errors.Is(compareErr, context.DeadlineExceeded) {
				page.BenchmarkUnavailable = "AT 응답 지연으로 벤치마크 비교를 아직 가져오지 못했습니다. 잠시 후 다시 시도해 주세요."
			} else if callErr, ok := compareErr.(*autotrader.CallError); ok && callErr.Status == http.StatusConflict {
				if callErr.Reason == "session_mismatch" {
					page.BenchmarkConflict = "세션 불일치로 비교할 수 없습니다. 벤치마크 기준 세션과 선택한 세션이 다릅니다."
				} else {
					page.BenchmarkConflict = "장중 수집 또는 세션 확인 불가로 비교할 수 없습니다. 장 마감 후 다시 가져와 주세요."
				}
				page.Benchmark = &krBenchmarkView{Provider: benchmarkProviderLabel(page.BenchmarkProvider), Preset: page.BenchmarkPreset, Basis: benchmarkBasisLabel(page.BenchmarkProvider), Session: page.Date}
			} else {
				page.BenchmarkUnavailable = "해당 세션의 벤치마크 비교 결과가 없습니다. 먼저 벤치마크를 가져와 주세요."
			}
		}
	}
	if statusResult != nil {
		id := r.URL.Query().Get("run_id")
		select {
		case result := <-statusResult:
			if result.err == nil && !result.completedAt.After(statusDeadline) {
				page.Receipt, page.RequestKind = &result.receipt, r.URL.Query().Get("kind")
			} else {
				page.ReceiptError, page.RunID = true, id
			}
		case <-r.Context().Done():
			page.ReceiptError, page.RunID = true, id
		case <-statusDone:
			// Stored reads may keep the handler busy past the status deadline.
			// Keep a result that completed in time when both channels are ready.
			select {
			case result := <-statusResult:
				if result.err == nil && !result.completedAt.After(statusDeadline) {
					page.Receipt, page.RequestKind = &result.receipt, r.URL.Query().Get("kind")
				} else {
					page.ReceiptError, page.RunID = true, id
				}
			default:
				page.ReceiptError, page.RunID = true, id
			}
		}
	}
	s.render(w, r, "kr-analysis-page", page, http.StatusOK)
}

func buildKRBenchmarkView(result autotrader.KRBenchmarkComparison) *krBenchmarkView {
	view := &krBenchmarkView{
		Provider: benchmarkProviderLabel(result.Provider), Preset: result.Preset,
		Basis: benchmarkBasisLabel(result.Provider), Status: benchmarkStatusLabel(result.Status),
		RunID: result.BenchmarkRunID, Session: result.SessionDate,
		FailureReason: result.BenchmarkFailureReason, Observed: result.BenchmarkObserved,
		Truncated: result.BenchmarkTruncated, NotComputable: result.Status == "not_computable",
	}
	if result.BenchmarkTotal != nil {
		view.Total, view.HasTotal = *result.BenchmarkTotal, true
	}
	view.OverlapAt10 = overlapText(result.OverlapAt10)
	view.OverlapAll = overlapText(result.OverlapAll)
	for _, metric := range result.OursMissingMetrics {
		view.MissingMetrics = append(view.MissingMetrics, krMetricView{Name: metricName(metric)})
	}
	for _, symbol := range result.OursOnly {
		view.OursOnly = append(view.OursOnly, krBenchmarkDiffView{Symbol: symbol})
	}
	for _, item := range result.TheirsOnly {
		reason := ""
		if item.Reason != nil {
			reason = missReasonLabel(*item.Reason)
		} else if view.NotComputable {
			reason = "우리 쪽 계산 불가"
		}
		view.TheirsOnly = append(view.TheirsOnly, krBenchmarkDiffView{Symbol: item.Symbol, Reason: reason})
	}
	return view
}

func overlapText(value *int) string {
	if value == nil {
		return "비교 불가"
	}
	return strconv.Itoa(*value) + "종목"
}

func benchmarkProviderLabel(provider string) string {
	switch provider {
	case "quantus_signals":
		return "퀀터스 신호"
	case "quantus_screener":
		return "퀀터스 스크리너"
	case "tradingview_screener":
		return "TradingView 스크리너"
	default:
		return provider
	}
}

func benchmarkBasisLabel(provider string) string {
	if provider == "tradingview_screener" {
		return "장 마감 후 수신 기준"
	}
	return "퀀터스 메타 종가 날짜 기준"
}

func benchmarkStatusLabel(status string) string {
	switch status {
	case "complete":
		return "비교 가능"
	case "observed_only":
		return "관측 범위 기준"
	case "not_computable":
		return "우리 결과 계산 불가"
	case "benchmark_failed":
		return "벤치마크 수집 실패"
	default:
		return "비교 결과 상태 확인 필요"
	}
}

func missReasonLabel(reason string) string {
	switch reason {
	case "not_computable":
		return "우리 쪽 계산 불가"
	case "provider_null":
		return "제공자 값 없음"
	case "not_provided":
		return "제공되지 않음"
	default:
		return reason
	}
}

func (p *krAnalysisPage) readScreenerRun(raw json.RawMessage) {
	var run krRunWire
	if decodeKeepingNumbers(raw, &run) != nil {
		return
	}
	p.ScreenerStatus = run.Status
	p.ScreenerChecked, p.ScreenerPassed, p.NotComputable = run.Checked, run.Passed, run.UndeterminableSymbols
	p.Cutoff = run.Cutoff
	keysFound := map[string]bool{}
	for _, row := range run.Rows {
		for key := range row.MetricValues {
			keysFound[key] = true
		}
	}
	for _, key := range sortedKeys(keysFound) {
		p.MetricNames = append(p.MetricNames, krMetricView{Key: key, Name: metricName(key)})
	}
	for _, row := range run.Rows {
		view := krScreenerRowView{Rank: strconv.Itoa(row.Rank), Symbol: row.Symbol}
		for _, column := range p.MetricNames {
			key := column.Key
			value, ok := row.MetricValues[key]
			if !ok {
				view.Metrics = append(view.Metrics, krMetricView{Value: "계산 불가"})
				continue
			}
			view.Metrics = append(view.Metrics, krMetricView{Value: displayValue(value)})
		}
		p.ScreenerRows = append(p.ScreenerRows, view)
	}
}

func (p *krAnalysisPage) readGradeRun(raw json.RawMessage) {
	var run krGradeWire
	if decodeKeepingNumbers(raw, &run) != nil {
		return
	}
	p.GradeRunID, p.GradeCutoff = run.ID, run.Cutoff
	keysFound := map[string]bool{}
	for _, row := range run.Rows {
		for key := range row.Points {
			keysFound[key] = true
		}
	}
	keys := sortedKeys(keysFound)
	for _, row := range run.Rows {
		view := krGradeRowView{Symbol: row.Symbol, Sector: row.Sector, Grade: gradeLabel(row.Letters), TechnicalRating: p.TechnicalRatings[row.Symbol]}
		for _, key := range keys {
			value, ok := row.Points[key]
			if !ok {
				view.Points = append(view.Points, krMetricView{Key: key, Name: metricName(key), Value: "—"})
				continue
			}
			view.Points = append(view.Points, krMetricView{Key: key, Name: metricName(key), Value: displayValue(value)})
		}
		p.GradeRows = append(p.GradeRows, view)
	}
}

func (p *krAnalysisPage) readTemperatures(raw []json.RawMessage) {
	for _, entry := range raw {
		var values map[string]any
		if decodeKeepingNumbers(entry, &values) != nil {
			continue
		}
		p.Temperatures = append(p.Temperatures, krTemperatureView{
			Date: anyString(values["session_date"]), Composite: anyString(values["composite"]),
			LongTrend: anyString(values["long_trend"]), ShortTrend: anyString(values["short_trend"]),
			RisingShare: anyString(values["rising_share"]), NearHigh: anyString(values["near_high"]),
			Overheat: anyString(values["overheat_minus_oversold"]), Basis: anyString(values["composite_basis"]),
		})
	}
	sort.Slice(p.Temperatures, func(i, j int) bool { return p.Temperatures[i].Date > p.Temperatures[j].Date })
}

func (s server) krAnalysisRun(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "same-origin")
	if !sameOrigin(r) {
		http.Error(w, "잘못된 요청입니다.", http.StatusForbidden)
		return
	}
	if s.krResearch == nil {
		http.Error(w, "분석 자료가 연결되지 않았습니다.", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	day, kind, preset := r.FormValue("date"), r.FormValue("kind"), r.FormValue("preset")
	if !validKRDate(day) || r.FormValue("run") != "true" {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	if day >= nowFunc().In(kst).Format(time.DateOnly) {
		http.Error(w, "선택한 기준일은 오늘 이전이어야 합니다.", http.StatusBadRequest)
		return
	}
	if !s.requireKRSession(w, r, day) {
		return
	}
	path := ""
	body := map[string]any{"run": true, "date": day}
	switch kind {
	case "screener":
		if preset == "" {
			http.Error(w, "스크리너를 선택해 주세요.", http.StatusBadRequest)
			return
		}
		path = "/trading/api/kr-screener/runs"
		body["preset"] = preset
	case "grades":
		path = "/trading/api/kr-screener/grades"
	case "temperature":
		path = "/trading/api/kr-market-temperature"
	default:
		http.Error(w, "지원하지 않는 분석 요청입니다.", http.StatusBadRequest)
		return
	}
	receipts, err := s.krResearch.RequestRun(r.Context(), path, body)
	var receipt autotrader.KRRunReceipt
	if err == nil && len(receipts.Runs) > 0 {
		receipt = receipts.Runs[0]
	}
	if err != nil || receipt.RunID == "" || !autotrader.ValidRunID(receipt.RunID) {
		http.Error(w, krRunRequestFailedText, http.StatusBadGateway)
		return
	}
	query := url.Values{"date": {day}, "run_id": {receipt.RunID}, "kind": {kind}}
	if preset != "" {
		query.Set("preset", preset)
	}
	http.Redirect(w, r, "/kr-analysis?"+query.Encode(), http.StatusSeeOther)
}

func (s server) krAnalysisBenchmark(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "same-origin")
	if !sameOrigin(r) {
		http.Error(w, "잘못된 요청입니다.", http.StatusForbidden)
		return
	}
	if s.krResearch == nil {
		http.Error(w, "분석 자료가 연결되지 않았습니다.", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	day, provider, preset := r.FormValue("date"), r.FormValue("provider"), r.FormValue("preset")
	if !validKRDate(day) || preset == "" || r.FormValue("run") != "true" {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	query := url.Values{"date": {day}, "preset": {r.FormValue("current_preset")}}
	if provider == "toss" {
		query.Set("benchmark_error", "toss")
		http.Redirect(w, r, "/kr-analysis?"+query.Encode(), http.StatusSeeOther)
		return
	}
	if day >= nowFunc().In(kst).Format(time.DateOnly) {
		http.Error(w, "선택한 기준일은 오늘 이전이어야 합니다.", http.StatusBadRequest)
		return
	}
	if !s.requireKRSession(w, r, day) {
		return
	}
	if _, err := s.krResearch.CaptureBenchmark(r.Context(), provider, preset, day); err != nil {
		query.Set("benchmark_error", "capture")
		http.Redirect(w, r, "/kr-analysis?"+query.Encode(), http.StatusSeeOther)
		return
	}
	query.Set("benchmark_provider", provider)
	query.Set("benchmark_preset", preset)
	http.Redirect(w, r, "/kr-analysis?"+query.Encode(), http.StatusSeeOther)
}

func (s server) krAnalysisStatus(w http.ResponseWriter, r *http.Request) {
	if s.krResearch == nil {
		http.Error(w, "분석 자료가 연결되지 않았습니다.", http.StatusServiceUnavailable)
		return
	}
	id := r.URL.Query().Get("run_id")
	receipt, err := s.krResearch.RunStatus(r.Context(), id)
	if err != nil {
		http.Error(w, "분석 실행 상태를 확인하지 못했습니다.", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if receipt.Status == "pending" {
		w.WriteHeader(http.StatusAccepted)
	}
	_ = json.NewEncoder(w).Encode(struct {
		Status string `json:"status"`
	}{receipt.Status})
}

// requireKRSession checks that day is a KRX session before a run or capture is
// sent. A lookup that fails is 503, and nothing upstream is called; a day that
// is not a session is 400 (hk 9881).
func (s server) requireKRSession(w http.ResponseWriter, r *http.Request, day string) bool {
	if s.krSessionCalendar == nil {
		http.Error(w, krCalendarUnavailableText, http.StatusServiceUnavailable)
		return false
	}
	isSession, err := s.krSessionCalendar.IsKRXSession(r.Context(), day)
	if err != nil {
		http.Error(w, krCalendarUnavailableText, http.StatusServiceUnavailable)
		return false
	}
	if !isSession {
		http.Error(w, "선택한 기준일은 KRX 거래 세션이 아닙니다.", http.StatusBadRequest)
		return false
	}
	return true
}

const krCalendarUnavailableText = "KRX 거래 일정을 확인할 수 없습니다. 잠시 후 다시 시도해 주세요."

// krRunRequestFailedText tells the operator a run may have been accepted, so
// the stored results come first (hk 9881).
const krRunRequestFailedText = "실행 요청 결과를 확인하지 못했습니다. 이미 접수되었을 수 있으니 저장된 결과를 먼저 확인한 뒤 다시 요청해 주세요."

func validKRDate(value string) bool {
	_, err := time.Parse(time.DateOnly, value)
	return err == nil && len(value) == len("2006-01-02")
}

func hasPreset(presets []krPresetView, id string) bool {
	for _, preset := range presets {
		if preset.ID == id {
			return true
		}
	}
	return false
}

func firstPreset(presets []krPresetView) string {
	if len(presets) == 0 {
		return ""
	}
	return presets[0].ID
}

func sortedKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// latestKRSession names the base session for the page: the last KRX session
// before today (hk 9126). It asks AT at most once per request, and only about
// the one candidate weekday; a session answer for a past date never changes, so
// it is kept and not asked again. A holiday, or an AT answer that did not come
// in time, falls back to the last session the board resolved, with a note. With
// none resolved yet, the weekday is shown as an unverified estimate: the page
// always has a date.
func (s server) latestKRSession(ctx context.Context, now time.Time) (string, string, error) {
	if s.krSessionCalendar == nil || s.atReads == nil {
		return "", "", errors.New("KRX session calendar unavailable")
	}
	local := now.In(kst)
	candidate := weekdayBefore(time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, kst))
	key := "kr:session:" + candidate
	isSession, known := s.atReads.recall(key).(bool)
	if !known {
		read := budgetedRead(ctx, s.atReads, key, func(c context.Context) (bool, error) {
			return s.krSessionCalendar.IsKRXSession(c, candidate)
		})
		if read.Usable() {
			isSession, known = read.Value, true
		}
	}
	if known && isSession {
		s.atReads.remember(krSessionLastKey, candidate)
		return candidate, "", nil
	}
	if last, ok := s.atReads.recall(krSessionLastKey).(string); ok {
		return last, "휴장 또는 AT 응답 지연으로 확인하지 못해 마지막으로 확인된 세션 " + last + " 기준", nil
	}
	estimate := candidate
	if known {
		// AT said the candidate is a holiday: the estimate is the weekday before it.
		day, _ := time.ParseInLocation(time.DateOnly, candidate, kst)
		estimate = weekdayBefore(day)
	}
	return estimate, "세션 확인 전이라 평일 " + estimate + " 기준으로 추정했습니다", nil
}

// krSessionLastKey names the last KRX session the board resolved.
const krSessionLastKey = "kr:session:last"

// weekdayBefore returns the date of the latest Monday-to-Friday day before
// day. Holidays are not known here; the caller checks them.
func weekdayBefore(day time.Time) string {
	for {
		day = day.AddDate(0, 0, -1)
		if wd := day.Weekday(); wd != time.Saturday && wd != time.Sunday {
			return day.Format(time.DateOnly)
		}
	}
}

func metricName(key string) string {
	if label := metricLabels[key]; label != "" {
		return label
	}
	return key
}

var metricLabels = map[string]string{
	"technical_rating": "기술 평가", "market_cap": "시가총액", "amount": "거래대금", "price": "종가",
	"turnover": "회전율", "frgn_net": "외국인 순매수 대금", "inst_net": "기관 순매수 대금",
	"indv_net": "개인 순매수 대금", "ret_1d": "1일 수익률", "w52_pos": "52주 위치", "rs_rank": "상대강도 순위",
	"value_grade": "가치 점수", "growth_grade": "성장 점수", "quality_grade": "수익성 점수", "momentum_grade": "모멘텀 점수",
	"per": "주가수익비율", "roe": "자기자본이익률", "profit_grade": "수익성 등급", "composite_grade": "종합 등급",
}

func gradeLabel(letters map[string]any) string {
	if len(letters) == 0 {
		return "—"
	}
	keys := make([]string, 0, len(letters))
	for key := range letters {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, metricName(key)+" "+displayValue(letters[key]))
	}
	return strings.Join(parts, " · ")
}

func anyString(value any) string {
	if value == nil {
		return "—"
	}
	return displayValue(value)
}

// decodeKeepingNumbers decodes JSON with numbers kept as their literal text,
// so a value prints with the digits AT sent (hk 9881).
func decodeKeepingNumbers(raw []byte, v any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	return decoder.Decode(v)
}

// displayValue writes a decoded JSON value: a number as its digits, an exponent
// written out in full, and anything else as fmt prints it.
func displayValue(value any) string {
	if n, ok := value.(json.Number); ok {
		return plainNumber(n.String())
	}
	return fmt.Sprint(value)
}

// plainNumber writes a JSON number literal without an exponent: 1e6 becomes
// 1000000, and a literal without one keeps the digits it was sent with.
func plainNumber(literal string) string {
	sign := ""
	if strings.HasPrefix(literal, "-") {
		sign, literal = "-", literal[1:]
	}
	mantissa, exponentLiteral := literal, ""
	hasExponent := false
	if i := strings.IndexAny(literal, "eE"); i >= 0 {
		hasExponent = true
		mantissa, exponentLiteral = literal[:i], literal[i+1:]
	}
	intPart, fracPart, _ := strings.Cut(mantissa, ".")
	digits := intPart + fracPart
	if strings.Trim(digits, "0") == "" {
		if !hasExponent {
			return sign + mantissa
		}
		return sign + "0"
	}
	exponent := 0
	if exponentLiteral != "" {
		var err error
		exponent, err = strconv.Atoi(exponentLiteral)
		if err != nil {
			return sign + literal
		}
	}
	maxInt := int(^uint(0) >> 1)
	minInt := -maxInt - 1
	if exponent > maxInt-len(intPart) || exponent < minInt+len(intPart) {
		return sign + literal
	}
	point := len(intPart) + exponent
	for len(digits) > 1 && digits[0] == '0' {
		digits = digits[1:]
		point--
	}
	digitCount := len(digits)
	if digitCount > 40 {
		return sign + literal
	}
	switch {
	case point <= 0:
		if point < -(39 - digitCount) {
			return sign + literal
		}
		digitCount += 1 - point
	case point >= len(digits):
		digitCount = point
	}
	if digitCount > 40 {
		return sign + literal
	}
	switch {
	case point <= 0:
		return sign + "0." + strings.Repeat("0", -point) + digits
	case point >= len(digits):
		return sign + digits + strings.Repeat("0", point-len(digits))
	default:
		return sign + digits[:point] + "." + digits[point:]
	}
}

func screenerStatus(status string) string {
	switch status {
	case "computed":
		return "계산 완료"
	case "not_computable":
		return "계산 불가"
	case "pending":
		return "실행 중"
	case "filtered_out":
		return "조건 미충족"
	default:
		return status
	}
}
