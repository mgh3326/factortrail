package board

import (
	"context"
	"sort"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const timelineRunLimit = 12

// CaptureSource reads one symbol's first stored mover capture for a trading
// date (KST, 2006-01-02). A nil capture means the symbol was never captured.
type CaptureSource interface {
	ReadCapture(ctx context.Context, date, symbol string) (*MoverCapture, error)
}

// timelineEntry is one point on the symbol's discovery-to-judgement line.
type timelineEntry struct {
	At      time.Time
	Capture bool
	// Capture entries
	CapturedAt, SourceReceivedAt string
	// Outcome entries (kr swing results, hk 8231): OutcomeDate is the exit or
	// touch session, shown instead of a time of day.
	Outcome, OutcomeDate string
	// Candidate entries: one entry per stored row, so a new_entry row and an
	// add_on row of the same run are two separate judgements.
	RunID, Board, RowKind, Score, Rank string
	Reasons                            []string
}

type timelineSection struct {
	Date                         string
	Entries                      []timelineEntry
	Reason                       string
	SkippedBeforeCapture, Failed int
}

var rowKindText = map[string]string{"new_entry": "신규 진입", "add_on": "추가 매수"}

// buildTimeline puts the first capture first and then every stored candidate
// row of the same trading day, in run-cutoff order. runs holds one stored
// symbol projection per run.
func buildTimeline(date, symbol string, capture *MoverCapture, runs []autotrader.ScoringRun) timelineSection {
	section := timelineSection{Date: date}
	if capture != nil {
		entry := timelineEntry{At: capture.CapturedAt, Capture: true, CapturedAt: date2(capture.CapturedAt)}
		if capture.SourceReceivedAt != nil {
			entry.SourceReceivedAt = date2(*capture.SourceReceivedAt)
		}
		section.Entries = append(section.Entries, entry)
	}
	sorted := append([]autotrader.ScoringRun(nil), runs...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].CutoffAt.Before(sorted[j].CutoffAt) })
	for _, run := range sorted {
		if capture != nil && run.CutoffAt.Before(capture.CapturedAt.Truncate(time.Minute)) {
			section.SkippedBeforeCapture++
			continue
		}
		for _, name := range boards {
			if !applies(run, name) {
				continue
			}
			for _, row := range run.Boards[name] {
				if row.Symbol != symbol {
					continue
				}
				section.Entries = append(section.Entries, timelineRow(run, name, row))
			}
		}
	}
	switch {
	case capture == nil && len(section.Entries) == 0:
		section.Reason = "이 거래일의 포착 기록과 후보 행이 없습니다."
	case capture == nil:
		section.Reason = "이 거래일의 움직임 포착 기록이 없습니다. 후보 행만 표시합니다."
	case len(section.Entries) == 1:
		section.Reason = "포착 이후 저장된 후보 행이 없습니다."
	}
	return section
}

func timelineRow(run autotrader.ScoringRun, board string, row autotrader.ScoringRow) timelineEntry {
	entry := timelineEntry{
		At: run.CutoffAt, RunID: shortID(run.ID), Board: label(board), RowKind: rowKindText[row.RowKind],
		Score: score(row, board), Rank: "—",
	}
	if row.Rank != nil {
		entry.Rank = strconv.Itoa(*row.Rank)
	}
	if state := run.States[board]; state.Reason != "" && (state.State == "held" || state.State == "unavailable") {
		entry.Reasons = append(entry.Reasons, "보드 "+stateLabel(state.State)+" · "+label(state.Reason))
	}
	if row.ExclusionReason != "" {
		entry.Reasons = append(entry.Reasons, "순위 제외 · "+label(row.ExclusionReason))
	}
	if reason := rowReason(row); reason != "" {
		entry.Reasons = append(entry.Reasons, label(reason))
	}
	return entry
}

func date2(t time.Time) string { return t.In(kst).Format("15:04:05") }

// timeline reads the symbol's capture and the stored symbol projection of each
// of the trading day's runs. It returns nil when the movers feature is off.
func (s server) timeline(ctx context.Context, market, symbol string, selected autotrader.ScoringRunSummary) *timelineSection {
	if s.movers == nil || market != "kr" {
		return nil
	}
	day := selected.CutoffAt.In(kst).Format("2006-01-02")
	// The run list and the capture are independent reads.
	var summaries []autotrader.ScoringRunSummary
	var capture *MoverCapture
	var err, captureErr error
	var reads errgroup.Group
	reads.Go(func() error {
		if s.sharesRuns() {
			summaries, err = s.recentRuns(ctx, market)
		} else {
			summaries, err = s.source.Runs(ctx, market)
		}
		return nil
	})
	reads.Go(func() error {
		if source, ok := s.movers.(CaptureSource); ok {
			capture, captureErr = source.ReadCapture(ctx, day, symbol)
		}
		return nil
	})
	_ = reads.Wait()
	if err != nil {
		return &timelineSection{Date: day, Reason: "회차 목록을 불러올 수 없습니다."}
	}
	var today []autotrader.ScoringRunSummary
	for _, summary := range summaries {
		if summary.CutoffAt.In(kst).Format("2006-01-02") == day {
			today = append(today, summary)
		}
	}
	sort.SliceStable(today, func(i, j int) bool { return today[i].CutoffAt.After(today[j].CutoffAt) })
	if len(today) > timelineRunLimit {
		today = today[:timelineRunLimit]
	}
	captureFailed := captureErr != nil
	if captureFailed {
		capture = nil
	}
	runs := make([]autotrader.ScoringRun, len(today))
	ok := make([]bool, len(today))
	var wg sync.WaitGroup
	for i, summary := range today {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var run autotrader.ScoringRun
			var err error
			if s.sharesRuns() {
				run, err = s.symbolRows(ctx, market, summary.ID, symbol)
			} else {
				run, err = s.source.Symbol(ctx, market, summary.ID, symbol)
			}
			runs[i], ok[i] = run, err == nil
		}()
	}
	wg.Wait()
	var loaded []autotrader.ScoringRun
	failed := 0
	for i := range runs {
		if ok[i] {
			loaded = append(loaded, runs[i])
		} else {
			failed++
		}
	}
	section := buildTimeline(day, symbol, capture, loaded)
	section.Failed = failed
	if captureFailed && section.Reason == "" {
		section.Reason = "포착 기록을 불러오지 못했습니다. 후보 행만 표시합니다."
	}
	return &section
}
