package board

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// SwingSource reads one trading date's kr-swing rows from AT (hk 8231). The
// read is read-only; its rows never feed a score or an order.
type SwingSource interface {
	KRSwingSignals(ctx context.Context, date string) (autotrader.KRSwingSignals, error)
}

// WithSwing shows the read-only swing marker on the kr symbol page.
func WithSwing(source SwingSource) Option {
	return func(s *server) { s.swingSource = source }
}

// swingSection is the marker block on the kr symbol page. Reason replaces the
// rows when AT could not answer, so an unavailable answer never reads as "no
// signal". Entries are the outcome results for the symbol timeline.
type swingSection struct {
	Date    string
	Reason  string
	Rows    []swingRow
	Entries []timelineEntry
}

type swingRow struct {
	Group, Meaning, Status      string
	CaptureTime, FirstEnterable string
	DisplayOnly                 bool
	Conditions                  []string
}

var (
	swingGroupText  = map[string]string{"A": "전체 규칙", "B": "돌파만", "C": "대조군 · 순위 매칭"}
	swingStatusText = map[string]string{"observing": "관찰 중", "completed": "완료"}
	swingFillText   = map[string]string{"filled": "체결", "unfilled_gap": "갭 상한 초과로 미체결"}
	swingTouchText  = map[string]string{
		"target":         "목표가 먼저 닿음",
		"stop":           "손절가 먼저 닿음",
		"none_in_window": "20거래일 안에 둘 다 닿지 않음",
		"unresolved":     "같은 봉에서 둘 다 닿아 순서 미확정",
		"unfilled":       "미체결",
	}
)

// swing reads the symbol's rows for the trading day of cutoff (KST). It returns
// nil when the feature is off, the market is not kr, or AT answered that the
// symbol has no row for the day. An error is shown as unavailable.
func (s server) swing(ctx context.Context, market, symbol string, cutoff time.Time) *swingSection {
	if s.swingSource == nil || market != "kr" {
		return nil
	}
	day := cutoff.In(kst).Format("2006-01-02")
	signals, err := s.swingSource.KRSwingSignals(ctx, day)
	if err != nil {
		return &swingSection{Date: day, Reason: swingUnavailableReason(err)}
	}
	var mine []autotrader.KRSwingSignal
	for _, sig := range signals.Signals {
		if sig.Symbol == symbol {
			mine = append(mine, sig)
		}
	}
	if len(mine) == 0 {
		return nil
	}
	section := &swingSection{Date: day}
	for _, sig := range mine {
		section.Rows = append(section.Rows, swingRowFor(sig))
	}
	// The stored order puts first_touch before horizon rows. The timeline reads
	// the D+1, D+5 and D+20 results first and the touch result after them.
	for _, kind := range []string{"horizon", "first_touch"} {
		for _, sig := range mine {
			section.Entries = append(section.Entries, swingOutcomeEntries(sig, kind)...)
		}
	}
	return section
}

// withSwingEntries adds the swing results to the symbol timeline. The timeline
// is created when the movers section is off, so the results still show.
func withSwingEntries(timeline *timelineSection, swing *swingSection) *timelineSection {
	if swing == nil || len(swing.Entries) == 0 {
		return timeline
	}
	if timeline == nil {
		timeline = &timelineSection{Date: swing.Date}
	}
	timeline.Entries = append(timeline.Entries, swing.Entries...)
	return timeline
}

func swingUnavailableReason(err error) string {
	var call *autotrader.CallError
	if errors.As(err, &call) {
		switch call.Code {
		case autotrader.ErrorCodeAuthMissing, autotrader.ErrorCodeAuthInvalid, autotrader.ErrorCodeScopeDenied:
			return "AT 인증 또는 권한 실패로 스윙 신호를 확인할 수 없습니다. 신호가 없다는 뜻이 아닙니다."
		}
	}
	return "AT에서 스윙 신호를 불러올 수 없어 확인할 수 없습니다. 신호가 없다는 뜻이 아닙니다."
}

func swingRowFor(sig autotrader.KRSwingSignal) swingRow {
	c := sig.Conditions
	return swingRow{
		Group:          sig.Group,
		Meaning:        swingGroupText[sig.Group],
		Status:         swingLabel(swingStatusText, sig.Status),
		CaptureTime:    date(sig.CaptureTime),
		FirstEnterable: date(sig.FirstEnterableAt),
		DisplayOnly:    sig.DisplayOnly,
		Conditions: []string{
			"돌파 · " + swingPassed(c.Breakout) + " · " + dailyBasisText(sig.SessionDate, sig.Close, sig.CaptureSource) + " · 직전 200세션 고가 " + swingText(c.PriorHigh),
			"정배열 · " + swingPassed(c.Aligned) + " · SMA20 " + swingText(c.SMA20) + " · SMA60 " + swingText(c.SMA60) + " · SMA120 " + swingText(c.SMA120),
			"거래대금 · " + swingPassed(c.ValueOK) + " · 20세션 중앙값 " + swingText(c.MedianValueKRW) + " 원",
		},
	}
}

// swingOutcomeEntries turns one signal's stored outcomes of one kind into
// timeline entries. Only settled outcomes exist, so an observing signal adds
// nothing here.
func swingOutcomeEntries(sig autotrader.KRSwingSignal, kind string) []timelineEntry {
	var rows []autotrader.KRSwingOutcome
	for _, o := range sig.Outcomes {
		if o.Kind == kind {
			rows = append(rows, o)
		}
	}
	// The horizon order is the board's, not the order AT happened to store.
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Horizon < rows[j].Horizon })
	var out []timelineEntry
	for _, o := range rows {
		text, when := swingOutcomeText(sig.Group, o)
		if sig.DisplayOnly {
			text = "표시 검수용 · " + text
		}
		out = append(out, timelineEntry{Outcome: text, OutcomeDate: when})
	}
	return out
}

func swingOutcomeText(group string, o autotrader.KRSwingOutcome) (text, when string) {
	if o.Kind == "first_touch" {
		when = swingSession(o.TouchSession)
		if o.FillStatus == "unfilled_gap" {
			return fmt.Sprintf("목표·손절 · 그룹 %s · %s", group, swingLabel(swingFillText, o.FillStatus)), when
		}
		return fmt.Sprintf("목표·손절 · 그룹 %s · %s · 최대 상승 %s · 최대 하락 %s",
			group, swingLabel(swingTouchText, swingText(o.TouchResult)), swingPercent(o.MFE), swingPercent(o.MAE)), when
	}
	when = swingSession(o.ExitSession)
	if o.FillStatus == "unfilled_gap" {
		return fmt.Sprintf("D+%d · 그룹 %s · %s", o.Horizon, group, swingLabel(swingFillText, o.FillStatus)), when
	}
	return fmt.Sprintf("D+%d · 그룹 %s · 진입가 %s (%s 정규장 시가 · 출처 AT 스윙 결과) · 순수익률 %s · 최대 상승 %s · 최대 하락 %s",
		o.Horizon, group, swingText(o.EntryPrice), swingEntryDay(o.EntrySession), swingPercent(o.NetReturn), swingPercent(o.MFE), swingPercent(o.MAE)), when
}

// swingLabel returns the Korean text for a code, or the code itself when the
// board has no text for it, so an unknown code is never shown as nothing.
func swingLabel(texts map[string]string, code string) string {
	if text, ok := texts[code]; ok {
		return text
	}
	return code
}

func swingPassed(v *bool) string {
	switch {
	case v == nil:
		return "미확인"
	case *v:
		return "통과"
	default:
		return "미통과"
	}
}

// swingText shows a stored value, or 미확인 when AT did not store it.
func swingText(v *string) string {
	if v == nil {
		return "미확인"
	}
	return *v
}

// swingEntryDay is the trading day the entry price belongs to.
func swingEntryDay(v *string) string {
	if v == nil {
		return "거래일 미확인"
	}
	return *v
}

// swingSession shows a session date, or - when the outcome has none (an
// unfilled outcome has no exit session, so the date is not unknown).
func swingSession(v *string) string {
	if v == nil {
		return "-"
	}
	return *v
}

// swingPercent shows a decimal return in return units as a signed percentage.
func swingPercent(v *string) string {
	if v == nil {
		return "미확인"
	}
	f, err := strconv.ParseFloat(*v, 64)
	if err != nil {
		return *v
	}
	return fmt.Sprintf("%+.2f%%", f*100)
}
