package autotrader

import (
	"context"
	"net/url"
	"time"
)

const (
	krSwingSignalsPath   = "/trading/api/kr-swing/signals"
	krSwingSchemaVersion = "kr-swing-signals/v1"
)

// KRSwingSignals is one KRX trading date's swing rows (AT hk 8231). The rows
// are read-only evidence shown beside a symbol; they never feed a score or an
// order.
type KRSwingSignals struct {
	SchemaVersion string          `json:"schema_version"`
	SessionDate   string          `json:"session_date"`
	Signals       []KRSwingSignal `json:"signals"`
}

// KRSwingSignal is one recorded signal. Group is A (the pre-registered rule),
// B (breakout only) or C (the rank-matched control). DisplayOnly marks the
// display-check symbols that are excluded from every performance reading.
// Status is "observing" until a first-touch outcome exists, then "completed".
type KRSwingSignal struct {
	SignalID         int64             `json:"signal_id"`
	RuleVersion      string            `json:"rule_version"`
	SessionDate      string            `json:"session_date"`
	Symbol           string            `json:"symbol"`
	Group            string            `json:"group"`
	DisplayOnly      bool              `json:"display_only"`
	Close            string            `json:"close"`
	Conditions       KRSwingConditions `json:"conditions"`
	CaptureTime      time.Time         `json:"capture_time"`
	CaptureSource    string            `json:"capture_source"`
	FirstEnterableAt time.Time         `json:"first_enterable_at"`
	UniverseBasis    string            `json:"universe_basis"`
	Status           string            `json:"status"`
	Outcomes         []KRSwingOutcome  `json:"outcomes"`
}

// KRSwingConditions is the condition record stored with a signal. Each value
// is a pointer so a key AT did not store reads as unknown, not as false.
type KRSwingConditions struct {
	Breakout           *bool   `json:"breakout"`
	Aligned            *bool   `json:"aligned"`
	ValueOK            *bool   `json:"value_ok"`
	PriorHigh          *string `json:"prior_high"`
	SMA20              *string `json:"sma20"`
	SMA60              *string `json:"sma60"`
	SMA120             *string `json:"sma120"`
	MedianValueKRW     *string `json:"median_value_krw"`
	RelativeStrength20 *string `json:"relative_strength_20"`
	CaptureAfterOpen   *bool   `json:"capture_after_open,omitempty"`
}

// KRSwingOutcome is one stored outcome row. Kind "horizon" carries the close
// to close result at D+1, D+5 or D+20; kind "first_touch" carries the target
// or stop result within the 20-session window. Values are decimal strings in
// return units: net_return is net of the round-trip cost; mfe and mae are the
// largest gain and drawdown seen in the window, not a P&L.
type KRSwingOutcome struct {
	Kind         string  `json:"kind"`
	Horizon      int     `json:"horizon"`
	FillStatus   string  `json:"fill_status"`
	EntrySession *string `json:"entry_session"`
	EntryPrice   *string `json:"entry_price"`
	ExitSession  *string `json:"exit_session"`
	NetReturn    *string `json:"net_return"`
	MFE          *string `json:"mfe"`
	MAE          *string `json:"mae"`
	TouchResult  *string `json:"touch_result"`
	TouchSession *string `json:"touch_session"`
}

// KRSwingSignals reads one trading date's kr-swing rows through the same
// candidate-scoring read gate as the other scoring reads. date is KST,
// 2006-01-02. An empty day is a valid answer with no signals.
func (s *Scoring) KRSwingSignals(ctx context.Context, date string) (KRSwingSignals, error) {
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return KRSwingSignals{}, &CallError{Code: ErrorCodeValidationError}
	}
	var out KRSwingSignals
	if err := s.get(ctx, krSwingSignalsPath, "", "", url.Values{"date": {date}}, &out); err != nil {
		return KRSwingSignals{}, err
	}
	if !out.valid(date) {
		return KRSwingSignals{}, scoringSchemaError()
	}
	return out, nil
}

func (r KRSwingSignals) valid(date string) bool {
	if r.SchemaVersion != krSwingSchemaVersion || r.SessionDate != date || r.Signals == nil {
		return false
	}
	for _, sig := range r.Signals {
		if !ValidSymbol(sig.Symbol) || sig.SessionDate != date || sig.Close == "" ||
			sig.CaptureTime.IsZero() || sig.FirstEnterableAt.IsZero() {
			return false
		}
		switch sig.Group {
		case "A", "B", "C":
		default:
			return false
		}
		switch sig.Status {
		case "observing", "completed":
		default:
			return false
		}
		for _, o := range sig.Outcomes {
			if !validSwingOutcome(o) {
				return false
			}
		}
	}
	return true
}

func validSwingOutcome(o KRSwingOutcome) bool {
	switch o.Kind {
	case "horizon", "first_touch":
	default:
		return false
	}
	switch o.Horizon {
	case 1, 5, 20:
	default:
		return false
	}
	switch o.FillStatus {
	case "filled", "unfilled_gap":
		return true
	}
	return false
}
