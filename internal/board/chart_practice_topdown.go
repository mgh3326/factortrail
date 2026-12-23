package board

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/topdown"
)

type topDownPracticeStore interface {
	InsertTopDownPractice(context.Context, predictions.TopDownPracticeRow) error
	ListTopDownPractice(context.Context, string, string, string, int64, int) ([]predictions.TopDownPracticeRow, error)
}

// topDownReviewReader is a practice store that also holds reviews of plans.
type topDownReviewReader interface {
	LatestTopDownReviews(context.Context, []int64) (map[int64]predictions.TopDownReview, error)
}

type topDownReviewLine struct{ Reason, Lesson, Reentry string }

var topDownStopReasonLabels = map[string]string{
	"grounds_broken": "근거 무효", "stop_too_tight": "좁은 손절폭", "against_htf_trend": "상위 추세 역행",
	"entered_early": "이른 진입", "volatility": "변동성", "other": "기타",
}

const topDownJournalPageSize = 10

type topDownEvidenceChoice struct {
	Key, Label string
	Checked    bool
}

var topDownEvidenceLabels = map[string]string{
	"htf_trend_agrees": "상위 추세 일치", "htf_zone": "상위 구간", "order_block": "오더블록",
	"fvg": "FVG", "fakeout": "거짓 돌파", "sweep": "유동성 스윕", "level": "가격 수준",
	"channel": "채널", "pattern": "패턴", "other": "기타",
}

var topDownTrendLabels = map[string]string{"up": "상승", "down": "하락", "range": "횡보"}

type topDownBarChoice struct{ Value, Label string }

type topDownView struct {
	Stage, Exit, Setup, Journal, Action, Message string
	OlderJournal                                 string
	JournalBefore                                int64
	Start, Cutoff, Trigger, TriggerMark          string
	Highs, Middles, Lows                         []string
	Plan                                         predictions.TopDownPracticeRow
	ZoneStart, ZoneEnd, ZoneA, ZoneB, Deadline   string
	Evidence                                     []topDownEvidenceChoice
	EvidenceCount                                int
	Risk                                         []topDownRiskPreviewRow
	Records                                      []topDownRecord
	ZoneBars                                     []topDownBarChoice
}

type topDownRecord struct {
	predictions.TopDownPracticeRow
	URL, TriggerText, CalledTrend, DetectedTrend, TrendGrade string
	EvidenceText                                             string
	Review                                                   *topDownReviewLine
	Risk                                                     []topDownRiskPreviewRow
	Outcome                                                  topDownOutcome
	Result                                                   practiceEventView
}

func topDownURL(market, symbol, tf, stage string, products ...string) string {
	product := ""
	if len(products) > 0 {
		product = products[0]
	}
	u := chartProductLink(market, product, symbol, tf)
	return u + "&td=" + stage
}

func (s server) topDownEntry(market, symbol, tf string) string {
	if _, ok := s.practice.(topDownPracticeStore); !ok {
		return ""
	}
	all, highs := topdown.Intervals(market)
	if len(highs) == 0 || len(all) < 3 {
		return ""
	}
	return topDownURL(market, symbol, tf, "setup")
}

func topDownStartOptions(p *topDownView, market string, all, highs []string) {
	for _, high := range highs {
		if chartMarketStep(market, high) > chartMarketStep(market, all[len(all)-2]) {
			p.Highs = append(p.Highs, high)
		}
	}
	p.Middles = all[1 : len(all)-1]
	p.Lows = all[2:]
	p.Plan.HTF, p.Plan.ZoneTF, p.Plan.TriggerTF = p.Highs[0], "4h", "1h"
}

func (s server) chartTopDown(w http.ResponseWriter, r *http.Request) {
	market, symbol, tf, ok := s.chartRequest(r)
	store, stored := s.practice.(topDownPracticeStore)
	if !ok || !stored || s.topDownEntry(market, symbol, tf) == "" {
		http.NotFound(w, r)
		return
	}
	post := r.Method == http.MethodPost
	if post && !sameOrigin(r) {
		http.NotFound(w, r)
		return
	}
	identity, ok := auth.IdentityFrom(r.Context())
	if !ok || strings.TrimSpace(identity.Email) == "" {
		http.Error(w, "로그인이 필요합니다.", http.StatusUnauthorized)
		return
	}
	if post {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
			return
		}
	}
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Cache-Control", "no-store")
	now := nowFunc()
	owner := auth.PrincipalKey(identity.Email)
	q := r.URL.Query()
	product := normalizeChartProduct(market, q.Get("product"))
	p := &topDownView{
		Stage: q.Get("td"), Exit: chartProductLink(market, product, symbol, tf),
		Setup: topDownURL(market, symbol, tf, "setup", product), Journal: topDownURL(market, symbol, tf, "journal", product),
	}
	v := chartView{Market: market, Symbol: symbol, TF: tf, Title: symbol + " 하향식 연습", TopDown: p}
	switch {
	case !post && p.Stage == "setup":
		all, highs := topdown.Intervals(market)
		topDownStartOptions(p, market, all, highs)
		p.Start = now.Add(-48 * time.Hour).In(kst).Format(practiceDateTime)
		s.renderChart(w, r, v, http.StatusOK)
	case !post && p.Stage == "journal":
		if before, err := strconv.ParseInt(q.Get("before"), 10, 64); err == nil && before > 0 {
			p.JournalBefore = before
		}
		s.loadTopDownJournal(r.Context(), store, &v, owner, now, q.Get("record"))
		s.renderChart(w, r, v, http.StatusOK)
	case !post && p.Stage == "start", post && (p.Stage == "trend" || p.Stage == "zone" || p.Stage == "trigger"):
		s.topDownReplay(w, r, v, store, owner, now)
	default:
		http.NotFound(w, r)
	}
}

func (s server) topDownReplay(w http.ResponseWriter, r *http.Request, v chartView, store topDownPracticeStore, owner string, now time.Time) {
	p := v.TopDown
	q := r.URL.Query()
	market, symbol := v.Market, v.Symbol
	high, zone, low := q.Get("td_htf"), q.Get("td_zone_tf"), q.Get("td_trigger_tf")
	if !topdown.ValidTimeframes(market, high, zone, low) {
		p.Stage, p.Message = "", "일봉 이상, 중간, 하위 시간 단위를 큰 순서대로 고르세요."
		s.renderChart(w, r, v, http.StatusUnprocessableEntity)
		return
	}

	start := p.Stage == "start"
	var cutoff time.Time
	var err error
	if start {
		cutoff, err = time.ParseInLocation(practiceDateTime, q.Get("start"), kst)
	} else {
		var secs int64
		secs, err = strconv.ParseInt(q.Get("cutoff"), 10, 64)
		cutoff = time.Unix(secs, 0)
	}
	if err != nil || cutoff.After(now) {
		p.Stage, p.Message = "", "현재 시각 이전의 재생 종료 시각을 입력하세요."
		s.renderChart(w, r, v, http.StatusUnprocessableEntity)
		return
	}
	ctx := r.Context()
	lower := s.topDownInput(ctx, market, symbol, low, cutoff)
	if len(lower.bars) == 0 {
		p.Stage, p.Message = "", "기준 시각에 마감된 하위 봉을 불러오지 못했습니다."
		s.renderChart(w, r, v, http.StatusServiceUnavailable)
		return
	}
	trigger := lower.bars[len(lower.bars)-1]
	if !trigger.Known || trigger.Partial || (!start && !trigger.End.Equal(cutoff)) {
		p.Stage, p.Message = "", "확인 가능한 하위 마감 봉을 고르세요."
		s.renderChart(w, r, v, http.StatusUnprocessableEntity)
		return
	}

	p.Cutoff, p.Trigger = practiceTime(trigger.End), practiceBarTime(trigger)
	p.Plan = predictions.TopDownPracticeRow{HTF: high, ZoneTF: zone, TriggerTF: low, HTFTrend: form(r, "td_htf_trend")}
	p.ZoneStart, p.ZoneEnd = form(r, "td_zone_start_t"), form(r, "td_zone_end_t")
	p.ZoneA, p.ZoneB = form(r, "td_zone_start_p"), form(r, "td_zone_end_p")
	status := http.StatusOK
	switch {
	case start:
		p.Stage = "trend"
	case topDownTrendLabels[p.Plan.HTFTrend] == "":
		p.Stage, p.Message, status = "trend", "상위 추세를 고르세요.", http.StatusUnprocessableEntity
	case p.Stage == "trend":
		p.Stage = "zone"
	default:
		middle := s.topDownInput(ctx, market, symbol, zone, trigger.End)
		if len(middle.bars) == 0 {
			p.Stage, p.Message = "", "중간 시간 단위의 마감 봉을 불러오지 못했습니다."
			s.renderChart(w, r, v, http.StatusServiceUnavailable)
			return
		}
		switch {
		case !parseTopDownZone(r, &p.Plan, middle.bars, trigger):
			p.Stage, p.Message, status = "zone", "서로 다른 마감 봉의 두 꼭짓점과 가격을 확인하세요.", http.StatusUnprocessableEntity
		case p.Stage == "zone":
			p.Stage = "trigger"
		case p.Stage == "trigger":
			if saved, saveStatus := s.saveTopDown(w, r, store, p, market, symbol, owner, trigger, middle.bars); saved {
				return
			} else {
				status = saveStatus
			}
		}
		if p.Stage == "zone" {
			s.renderTopDownReplay(w, r, &v, middle, zone, status, trigger.End)
			return
		}
	}

	if p.Deadline == "" {
		p.Deadline = "24"
	}
	switch p.Stage {
	case "trend":
		in := s.topDownInput(ctx, market, symbol, high, trigger.End)
		s.renderTopDownReplay(w, r, &v, in, high, status, trigger.End)
	case "zone":
		in := s.topDownInput(ctx, market, symbol, zone, trigger.End)
		s.renderTopDownReplay(w, r, &v, in, zone, status, trigger.End)
	case "trigger":
		p.Evidence = topDownEvidenceChoices(r.PostForm["td_evidence"])
		for _, item := range p.Evidence {
			if item.Checked {
				p.EvidenceCount++
			}
		}
		s.renderTopDownReplay(w, r, &v, lower, low, status, trigger.End)
	}
}

func (s server) topDownInput(ctx context.Context, market, symbol, tf string, cutoff time.Time) chartInput {
	v := chartView{Market: market, Symbol: symbol, TF: tf, Practice: &practiceView{}}
	return s.practiceInput(ctx, &v, cutoff)
}

func (s server) renderTopDownReplay(w http.ResponseWriter, r *http.Request, v *chartView, in chartInput, tf string, status int, cutoff time.Time) {
	p := v.TopDown
	if len(in.bars) == 0 {
		p.Stage, p.Message = "", "선택한 시간 단위의 마감 봉을 불러오지 못했습니다."
		s.renderChart(w, r, *v, http.StatusServiceUnavailable)
		return
	}
	q := url.Values{
		"market": {v.Market}, "symbol": {v.Symbol}, "tf": {v.TF}, "td": {p.Stage},
		"td_htf": {p.Plan.HTF}, "td_zone_tf": {p.Plan.ZoneTF}, "td_trigger_tf": {p.Plan.TriggerTF},
		"cutoff": {strconv.FormatInt(cutoff.Unix(), 10)},
	}
	p.Action = "/symbol/chart/practice?" + q.Encode()
	v.TF = tf
	if p.Stage == "zone" {
		for i := len(in.bars) - 1; i >= 0; i-- {
			bar := in.bars[i]
			if bar.Known && !bar.Partial {
				p.ZoneBars = append(p.ZoneBars, topDownBarChoice{practiceBarTime(bar), practiceTime(bar.At)})
			}
		}
	}
	s.buildTopDownChart(r.Context(), v, in)
	s.renderChart(w, r, *v, status)
}

func (s server) buildTopDownChart(ctx context.Context, v *chartView, in chartInput) {
	v.Practice = &practiceView{}
	last := len(in.bars) - 1
	in.lines = s.practiceLines(ctx, v, in.bars[last])
	buildPracticeChart(v, in, last)
}

func (s server) saveTopDown(w http.ResponseWriter, r *http.Request, store topDownPracticeStore, p *topDownView, market, symbol, owner string, trigger chartBar, zone []chartBar) (bool, int) {
	for key, value := range map[string]string{"td_htf": p.Plan.HTF, "td_zone_tf": p.Plan.ZoneTF, "td_trigger_tf": p.Plan.TriggerTF} {
		r.PostForm.Set(key, value)
	}
	row, valid := parseTopDownForm(r, market, symbol, p.Plan.TriggerTF, trigger, zone)
	p.Plan, p.TriggerMark, p.Deadline = row, form(r, "td_trigger_mark"), form(r, "td_deadline")
	p.Risk = topDownRiskPreview(market, row.Direction, row.Entry, row.Stop, row.Target, row.Target2)
	row.OwnerEmail = owner
	switch {
	case !valid || p.TriggerMark != p.Trigger:
		p.Message = "기준 봉을 표시하고 진입·손절·목표가, 관찰 기한과 근거를 확인하세요."
		return false, http.StatusUnprocessableEntity
	case store.InsertTopDownPractice(r.Context(), row) != nil:
		p.Message = "연습 기록을 저장하지 못했습니다."
		return false, http.StatusServiceUnavailable
	default:
		http.Redirect(w, r, p.Journal, http.StatusSeeOther)
		return true, http.StatusSeeOther
	}
}

func topDownEvidenceChoices(selected []string) []topDownEvidenceChoice {
	var choices []topDownEvidenceChoice
	for _, key := range predictions.TopDownEvidenceKeys {
		choices = append(choices, topDownEvidenceChoice{key, topDownEvidenceLabels[key], slices.Contains(selected, key)})
	}
	return choices
}

func (s server) loadTopDownJournal(ctx context.Context, store topDownPracticeStore, v *chartView, owner string, now time.Time, recordID string) {
	p := v.TopDown
	rows, err := store.ListTopDownPractice(ctx, owner, v.Market, v.Symbol, p.JournalBefore, topDownJournalPageSize+1)
	if err != nil {
		p.Message = "연습 기록을 불러오지 못했습니다."
		return
	}
	pageURL := p.Journal
	if p.JournalBefore > 0 {
		pageURL += "&before=" + strconv.FormatInt(p.JournalBefore, 10)
	}
	if len(rows) > topDownJournalPageSize {
		rows = rows[:topDownJournalPageSize]
		p.OlderJournal = p.Journal + "&before=" + strconv.FormatInt(rows[len(rows)-1].ID, 10)
	}
	type seriesKey struct {
		tf     string
		cutoff time.Time
	}
	inputs := map[seriesKey]chartInput{}
	read := func(tf string, cutoff time.Time) chartInput {
		key := seriesKey{tf, cutoff}
		if in, ok := inputs[key]; ok {
			return in
		}
		in := s.topDownInput(ctx, v.Market, v.Symbol, tf, cutoff)
		inputs[key] = in
		return in
	}
	for i, row := range rows {
		record := topDownRecord{
			TopDownPracticeRow: row, TriggerText: practiceTime(row.TriggerAt),
			CalledTrend: topDownTrendLabels[row.HTFTrend], DetectedTrend: "—", TrendGrade: "자료 부족",
			URL:  pageURL + "&record=" + strconv.FormatInt(row.ID, 10),
			Risk: topDownRiskPreview(row.Market, row.Direction, row.Entry, row.Stop, row.Target, row.Target2),
		}
		var labels []string
		for _, evidence := range row.Evidence {
			labels = append(labels, topDownEvidenceLabels[evidence])
		}
		record.EvidenceText = strings.Join(labels, " · ")

		in := read(row.TriggerTF, now)
		trigger, ok := topdown.BarAt(in.bars, row.TriggerAt)
		deadline := topdown.ObservationEnd(row)
		if !ok || (!deadline.After(now) && in.bars[len(in.bars)-1].End.Before(deadline)) {
			history := s.practiceHistory(ctx, predictions.PracticeRow{Market: row.Market, Symbol: row.Symbol,
				TF: row.TriggerTF, CursorAt: row.TriggerAt, Deadline: row.Deadline}, now)
			if len(history) > 0 {
				in.bars = history
				trigger, ok = topdown.BarAt(history, row.TriggerAt)
			}
		}
		if ok {
			cutoff := trigger.End
			if row.Market == "binance" && row.HTF == "1d" {
				// Binance daily candles close at midnight UTC. Every trigger
				// before the next close shares the same completed candles.
				cutoff = cutoff.UTC().Truncate(24 * time.Hour)
			}
			higher := read(row.HTF, cutoff)
			end := sort.Search(len(higher.bars), func(i int) bool {
				return higher.bars[i].End.After(trigger.End)
			})
			if end > 0 {
				detection, _ := practicePatterns(row.Market, row.HTF, practiceSeriesSession(row.Market, row.HTF, ""), higher.bars[:end])
				trend := topDownTrendState(detection.Pivots, trigger.End)
				record.DetectedTrend, record.TrendGrade = topDownTrendLabels[trend], "불일치"
				if trend == row.HTFTrend {
					record.TrendGrade = "일치"
				}
			}
			if (recordID == "" && i == 0) || recordID == strconv.FormatInt(row.ID, 10) {
				start := practiceIndex(in.bars, trigger.At)
				inForChart := in
				inForChart.bars = in.bars[max(0, start-50):min(len(in.bars), start+row.Deadline+1)]
				v.TF, p.Trigger = row.TriggerTF, practiceBarTime(trigger)
				s.buildTopDownChart(ctx, v, inForChart)
			}
		}
		record.Outcome = observeTopDown(row, in.bars, now, true)
		record.Result = practiceEventText(record.Outcome.Event)
		p.Records = append(p.Records, record)
	}
	addTopDownReviews(ctx, store, p)
}

// addTopDownReviews puts each listed plan's newest review on its row. The
// journal stays readable when they cannot be read.
func addTopDownReviews(ctx context.Context, store topDownPracticeStore, p *topDownView) {
	reader, ok := store.(topDownReviewReader)
	if !ok || len(p.Records) == 0 {
		return
	}
	ids := make([]int64, len(p.Records))
	for i, record := range p.Records {
		ids[i] = record.ID
	}
	reviews, err := reader.LatestTopDownReviews(ctx, ids)
	if err != nil {
		p.Message = "손절 검토를 불러오지 못했습니다."
		return
	}
	for i := range p.Records {
		review, ok := reviews[p.Records[i].ID]
		if !ok {
			continue
		}
		var grounds []string
		for _, key := range review.ReentryEvidence {
			grounds = append(grounds, topDownEvidenceLabels[key])
		}
		p.Records[i].Review = &topDownReviewLine{
			Reason: topDownStopReasonLabels[review.StopReason], Lesson: review.Lesson,
			Reentry: strings.Join(grounds, " · "),
		}
	}
}
