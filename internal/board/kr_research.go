package board

import (
	"context"
	"encoding/json"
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
}

func WithKRResearch(client KRResearchClient) Option {
	return func(s *server) { s.krResearch = client }
}

type marketRankRow struct {
	Market, Symbol, Name string
	Change, Value, Cap   string
	ChangeNumber         float64
	ValueNumber          float64
	CapNumber            float64
}

type marketSnapshotView struct {
	Rows                          []marketRankRow
	FetchedAt, Source, SnapshotID string
	RowCount                      int
	Error                         bool
	Message                       string
}

func (s server) marketSnapshot(w http.ResponseWriter, r *http.Request) {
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
	for _, rows := range [][]autotrader.KRMarketRankingRow{data.TopGainers, data.TopLosers, data.TopTradingValue} {
		for _, row := range rows {
			bySymbol[row.Symbol] = row
		}
	}
	view := marketSnapshotView{FetchedAt: data.PublishedAt.In(kst).Format("2006-01-02 15:04:05 KST"), Source: marketSourceLabel(data.Source), SnapshotID: data.SnapshotID, RowCount: data.RowCount}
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
	sort.Slice(view.Rows, func(i, j int) bool { return view.Rows[i].Symbol < view.Rows[j].Symbol })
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

type krPresetView struct{ ID, Name string }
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
	Presets                    []krPresetView
	MetricNames                []krMetricView
	ScreenerStatus             string
	ScreenerChecked            int
	ScreenerPassed             int
	NotComputable              int
	Cutoff                     string
	ScreenerRows               []krScreenerRowView
	GradeRunID, GradeCutoff    string
	GradeRows                  []krGradeRowView
	Temperatures               []krTemperatureView
	TechnicalRatings           map[string]string
	ShowTechnicalRating        bool
	Receipt                    *autotrader.KRRunReceipt
	RequestKind                string
	Unavailable                bool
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

func (s server) krAnalysisPage(w http.ResponseWriter, r *http.Request) {
	page := krAnalysisPage{Date: time.Now().In(kst).Format(time.DateOnly)}
	if value := r.URL.Query().Get("date"); validKRDate(value) {
		page.Date = value
	}
	page.Preset = r.URL.Query().Get("preset")
	if page.Preset == "" {
		page.Preset = "quantus_v2"
	}
	if id := r.URL.Query().Get("run_id"); id != "" && autotrader.ValidRunID(id) && s.krResearch != nil {
		if receipt, err := s.krResearch.RunStatus(r.Context(), id); err == nil {
			page.Receipt, page.RequestKind = &receipt, r.URL.Query().Get("kind")
		}
	}
	if s.krResearch == nil {
		page.Unavailable = true
		s.render(w, r, "kr-analysis-page", page, http.StatusOK)
		return
	}
	catalog, err := s.krResearch.ScreenerPresets(r.Context())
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
				page.Presets = append(page.Presets, krPresetView{ID: id, Name: name})
			}
		}
		if !hasPreset(page.Presets, page.Preset) {
			page.Preset = firstPreset(page.Presets)
		}
		if page.Preset != "" {
			if runs, readErr := s.krResearch.ScreenerRuns(r.Context(), page.Preset, page.Date); readErr == nil && len(runs.Runs) > 0 {
				page.readScreenerRun(runs.Runs[0])
			} else if readErr != nil {
				page.ErrorMessage = "저장된 스크리너 결과를 불러오지 못했습니다."
			}
		}
		if ratings, readErr := s.krResearch.TechnicalRatings(r.Context(), page.Date); readErr == nil {
			page.TechnicalRatings = make(map[string]string, len(ratings.Ratings))
			for _, rating := range ratings.Ratings {
				page.TechnicalRatings[rating.Symbol] = rating.RatingAll.String()
			}
			page.ShowTechnicalRating = len(ratings.Ratings) > 0
		}
		if grades, readErr := s.krResearch.Grades(r.Context(), page.Date); readErr == nil && len(grades.Run) > 0 && string(grades.Run) != "null" {
			page.readGradeRun(grades.Run)
		}
		toDay, _ := time.Parse(time.DateOnly, page.Date)
		from := toDay.AddDate(0, 0, -30).Format(time.DateOnly)
		if temps, readErr := s.krResearch.MarketTemperatures(r.Context(), from, page.Date); readErr == nil {
			page.readTemperatures(temps.Sessions)
		}
	}
	s.render(w, r, "kr-analysis-page", page, http.StatusOK)
}

func (p *krAnalysisPage) readScreenerRun(raw json.RawMessage) {
	var run krRunWire
	if json.Unmarshal(raw, &run) != nil {
		return
	}
	p.ScreenerStatus = run.Status
	p.ScreenerChecked, p.ScreenerPassed, p.NotComputable = run.Checked, run.Passed, run.UndeterminableSymbols
	p.Cutoff = run.Cutoff
	if len(run.Rows) > 0 {
		for _, key := range metricKeys(run.Rows[0].MetricValues) {
			p.MetricNames = append(p.MetricNames, krMetricView{Key: key, Name: metricName(key)})
		}
	}
	for _, row := range run.Rows {
		view := krScreenerRowView{Rank: strconv.Itoa(row.Rank), Symbol: row.Symbol, TechnicalRating: p.TechnicalRatings[row.Symbol]}
		for _, column := range p.MetricNames {
			key := column.Key
			value, ok := row.MetricValues[key]
			if !ok {
				view.Metrics = append(view.Metrics, krMetricView{Value: "계산 불가"})
				continue
			}
			view.Metrics = append(view.Metrics, krMetricView{Value: fmt.Sprint(value)})
		}
		p.ScreenerRows = append(p.ScreenerRows, view)
	}
}

func (p *krAnalysisPage) readGradeRun(raw json.RawMessage) {
	var run krGradeWire
	if json.Unmarshal(raw, &run) != nil {
		return
	}
	p.GradeRunID, p.GradeCutoff = run.ID, run.Cutoff
	var keys []string
	if len(run.Rows) > 0 {
		keys = metricKeys(run.Rows[0].Points)
	}
	for _, row := range run.Rows {
		view := krGradeRowView{Symbol: row.Symbol, Sector: row.Sector, Grade: gradeLabel(row.Letters), TechnicalRating: p.TechnicalRatings[row.Symbol]}
		for _, key := range keys {
			value, ok := row.Points[key]
			if !ok {
				view.Points = append(view.Points, krMetricView{Key: key, Name: metricName(key), Value: "—"})
				continue
			}
			view.Points = append(view.Points, krMetricView{Key: key, Name: metricName(key), Value: fmt.Sprint(value)})
		}
		p.GradeRows = append(p.GradeRows, view)
	}
}

func (p *krAnalysisPage) readTemperatures(raw []json.RawMessage) {
	for _, entry := range raw {
		var values map[string]any
		if json.Unmarshal(entry, &values) != nil {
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
	if err != nil || len(receipts.Runs) == 0 {
		http.Error(w, "분석 실행을 요청하지 못했습니다. 잠시 후 다시 시도해 주세요.", http.StatusBadGateway)
		return
	}
	receipt := receipts.Runs[0]
	if receipt.RunID == "" || !autotrader.ValidRunID(receipt.RunID) {
		http.Error(w, "분석 실행 확인 정보를 받지 못했습니다.", http.StatusBadGateway)
		return
	}
	query := url.Values{"date": {day}, "run_id": {receipt.RunID}, "kind": {kind}}
	if preset != "" {
		query.Set("preset", preset)
	}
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

func metricKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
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
		parts = append(parts, metricName(key)+" "+fmt.Sprint(letters[key]))
	}
	return strings.Join(parts, " · ")
}

func anyString(value any) string {
	if value == nil {
		return "—"
	}
	return fmt.Sprint(value)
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
