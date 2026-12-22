package board

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// PredictionSource lists the stored chart predictions (hk 8835).
type PredictionSource interface {
	List(context.Context, predictions.Filter) ([]predictions.Row, error)
}

// WithPredictions marks each prediction of the 1h symbol chart at its target
// bar and adds a scoring panel (hk 8836). bars reads the target bars the
// scores are judged on. Without it the chart shows no predictions at all.
func WithPredictions(src PredictionSource, bars predictionscore.BarReader) Option {
	return func(s *server) { s.predictions, s.predictionBars = src, bars }
}

// predictionChartTF is the one timeframe whose chart carries predictions.
const predictionChartTF = "1h"

// chartScoreRow is one aggregate row of the panel.
type chartScoreRow struct {
	Label                                 string
	Blind                                 bool
	Author                                string
	Count, Hits, Misses, Pending, Unknown int
	HitRate, AvgProbability, Brier        string
}

// listPredictions reads the stored predictions of one symbol; nil, with a note
// on the view when needed, if the chart shows none.
func (s server) listPredictions(ctx context.Context, v *chartView, market, symbol string) []predictions.Row {
	if s.predictions == nil || v.TF != predictionChartTF {
		return nil
	}
	sym := predictionscore.BoardSymbol(market, symbol)
	if sym == "" {
		return nil
	}
	ctx, stage := observe.Start(ctx, observe.StageChartPredictions)
	defer stage.End()
	rows, err := s.predictions.List(ctx, predictions.Filter{Symbol: sym, Limit: predictions.MaxListLimit})
	if err != nil {
		if ctx.Err() != nil {
			v.ScoresFailed = true
		}
		v.Notes = append(v.Notes, "예측을 불러오지 못했습니다")
		return nil
	}
	return rows
}

// scorePredictions scores the predictions whose target bar lies at or after
// from and adds the panel's aggregates to the view.
func (s server) scorePredictions(ctx context.Context, v *chartView, market, symbol string, rows []predictions.Row, bars []chartBar, from, now time.Time) []predictionscore.Scored {
	if len(rows) == 0 {
		return nil
	}
	inView := rows[:0:0]
	for _, row := range rows {
		if row.TF == predictionChartTF && !row.TargetBarOpenAt.Before(from) {
			inView = append(inView, row)
		}
	}
	if len(rows) == predictions.MaxListLimit {
		v.Notes = append(v.Notes, "예측은 최근 "+strconv.Itoa(predictions.MaxListLimit)+"건까지만 읽었습니다")
	}
	if len(inView) == 0 {
		return nil
	}
	reader := s.predictionBars
	if market == "upbit" {
		snapshot := make(chartPredictionBars, len(bars))
		for _, b := range bars {
			snapshot[b.At.UTC()] = b
		}
		reader = snapshot
	}
	report := predictionscore.Score(ctx, reader, inView, now)
	for _, a := range report.Aggregates {
		row := chartScoreRow{
			Label: modeLabel(a.Mode), Blind: a.Mode == predictions.ModeBlind, Author: a.Author,
			Count: a.Count, Hits: a.Hits, Misses: a.Misses, Pending: a.Pending, Unknown: a.Unknown,
			HitRate: "—", Brier: "—", AvgProbability: strconv.FormatFloat(a.AvgProbability, 'f', 3, 64),
		}
		if a.HitRate != nil {
			row.HitRate = strconv.FormatFloat(*a.HitRate*100, 'f', 1, 64) + "%"
		}
		if a.Brier != nil {
			row.Brier = strconv.FormatFloat(*a.Brier, 'f', 4, 64)
		}
		v.Scores = append(v.Scores, row)
	}
	return report.Rows
}

// chartPredictionBars reuses the plotted Upbit bars for scoring.
type chartPredictionBars map[time.Time]chartBar

func (bars chartPredictionBars) TargetBars(_ context.Context, _ predictionscore.Symbol, _ string, opens []time.Time) map[time.Time]predictionscore.Lookup {
	out := make(map[time.Time]predictionscore.Lookup, len(opens))
	for _, open := range opens {
		b, ok := bars[open.UTC()]
		switch {
		case !ok:
			out[open] = predictionscore.Lookup{Err: predictionscore.ErrBarMissing}
		case !b.Known:
			out[open] = predictionscore.Lookup{Err: predictionscore.ErrCoverageUnknown}
		default:
			out[open] = predictionscore.Lookup{Bar: predictionscore.Bar{OpenAt: b.At, CloseAt: b.End,
				Open: b.OpenS, High: b.HighS, Low: b.LowS, Close: b.CloseS, Partial: b.Partial}}
		}
	}
	return out
}

func modeLabel(mode string) string {
	if mode == predictions.ModeBlind {
		return "블라인드"
	}
	return "라이브"
}

func resultLabel(result string) string {
	switch result {
	case predictionscore.Hit:
		return "적중"
	case predictionscore.Miss:
		return "실패"
	case predictionscore.Pending:
		return "진행 중"
	}
	return "불명"
}

func predictionReason(reason string) string {
	switch reason {
	case predictionscore.ReasonTargetBarOpen:
		return "대상 봉이 아직 닫히지 않음"
	case predictionscore.ReasonBarMissing:
		return "대상 봉이 저장되어 있지 않음"
	case predictionscore.ReasonCoverageUnknown:
		return "대상 봉의 가격이나 분봉 범위를 확인하지 못함"
	case predictionscore.ReasonSourceError:
		return "대상 봉을 읽지 못함"
	case predictionscore.ReasonNotConfigured:
		return "대상 봉을 읽는 소스가 설정되지 않음"
	}
	return ""
}

func kindLabel(kind, level string) string {
	switch kind {
	case predictions.KindCloseAbove:
		return "종가 " + level + " 초과"
	case predictions.KindCloseBelow:
		return "종가 " + level + " 미만"
	case predictions.KindTouchAbove:
		return "고가 " + level + " 이상 터치"
	}
	return "저가 " + level + " 이하 터치"
}

const rationaleTipRunes = 300

func predictionTip(p predictionscore.Scored, level string, off bool) string {
	parts := []string{
		modeLabel(p.Mode) + " · " + p.Author,
		kindLabel(p.Kind, level),
		"확률 " + p.Probability,
		resultLabel(p.Result),
	}
	if reason := predictionReason(p.Reason); reason != "" && p.Result != predictionscore.Hit && p.Result != predictionscore.Miss {
		parts[3] += " (" + reason + ")"
	}
	if p.TargetBar != nil {
		parts = append(parts, "대상 봉 고 "+p.TargetBar.High+" 저 "+p.TargetBar.Low+" 종 "+p.TargetBar.Close)
	}
	if p.Rationale != nil && *p.Rationale != "" {
		text := []rune(*p.Rationale)
		if len(text) > rationaleTipRunes {
			text = append(text[:rationaleTipRunes], '…')
		}
		parts = append(parts, "근거: "+string(text))
	}
	parts = append(parts, "작성 "+p.CreatedAt.In(kst).Format("01-02 15:04")+" KST")
	if off {
		parts = append(parts, "수준이 차트 가격 범위 밖이라 가장자리에 표시")
	}
	return strings.Join(parts, " · ")
}

func resultGlyph(result string) string {
	switch result {
	case predictionscore.Hit:
		return "✓"
	case predictionscore.Miss:
		return "✗"
	case predictionscore.Unknown:
		return "?"
	}
	return ""
}
