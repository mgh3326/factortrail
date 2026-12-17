package topdown

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type evalKlines struct {
	missing func(time.Time) bool
	err     error
}

func (k evalKlines) ClosedUntil(_ context.Context, _, _ string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	var out []binancepublic.Kline
	for at := cutoff.Truncate(time.Hour).Add(-time.Hour); count > 0; at, count = at.Add(-time.Hour), count-1 {
		if k.missing == nil || !k.missing(at) {
			out = append([]binancepublic.Kline{{Open: at, Close: at.Add(time.Hour), O: "101", H: "102", L: "100.5", C: "101", BaseVolume: "1"}}, out...)
		}
	}
	return out, k.err
}

// The reasons a plan's outcome is unknown, and what an unfilled one is worth.
func TestEvaluate(t *testing.T) {
	trigger := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	now := trigger.Add(48 * time.Hour)
	row := predictions.TopDownPracticeRow{Market: "binance", Symbol: "SYNUSDT", TriggerTF: "1h", TriggerAt: trigger,
		Direction: "bull", Entry: "100", Stop: "98", Target: "104", Deadline: 4}
	upbit := row
	upbit.Market = "upbit"
	for _, tc := range []struct {
		name          string
		klines        Klines
		row           predictions.TopDownPracticeRow
		now           time.Time
		event, reason string
		after         string
	}{
		{"another market", evalKlines{}, upbit, now, "unknown", "no bar source", ""},
		{"no reader", nil, row, now, "unknown", "not configured", ""},
		{"read failure", evalKlines{err: errors.New("down")}, row, now, "unknown", "could not be read", ""},
		{"trigger bar missing", evalKlines{missing: func(at time.Time) bool { return at.Equal(trigger) }}, row, now, "unknown", "trigger bar is missing", ""},
		{"bar missing", evalKlines{missing: func(at time.Time) bool { return at.Equal(trigger.Add(2 * time.Hour)) }}, row, now, "unknown", "missing or incomplete", ""},
		{"window ended without its bars", evalKlines{missing: func(at time.Time) bool { return at.After(trigger.Add(time.Hour)) }}, row, now, "unknown", "observation window are missing", ""},
		{"window open", evalKlines{}, row, trigger.Add(2 * time.Hour), "pending", "", ""},
		{"never filled", evalKlines{}, row, now, "not_entered", "", "0.00"},
	} {
		got := Evaluate(context.Background(), tc.klines, tc.row, tc.now)
		if got.Event != tc.event || !strings.Contains(got.Reason, tc.reason) || (tc.reason == "") != (got.Reason == "") ||
			got.RAfterCost != tc.after || got.NetR != nil {
			t.Errorf("%s = %+v", tc.name, got)
		}
	}
}
