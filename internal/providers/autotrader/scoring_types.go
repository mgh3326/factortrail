package autotrader

import (
	"strings"
	"time"
)

// ScoringRunSummary identifies a stored run. A nil PriceBasisAt is supported
// for runs whose price provenance was not recorded.
type ScoringRunSummary struct {
	ID               string     `json:"run_id"`
	Market           string     `json:"market"`
	Session          string     `json:"session"`
	CutoffAt         time.Time  `json:"cutoff_at"`
	StoredAt         time.Time  `json:"stored_at"`
	PriceBasisAt     *time.Time `json:"price_basis_at"`
	PriceBasisReason string     `json:"price_basis_reason"`
}

func (r ScoringRunSummary) valid() bool {
	return ValidRunID(r.ID) && ValidMarket(r.Market) && r.Session != "" &&
		!r.CutoffAt.IsZero() && !r.StoredAt.IsZero()
}

type ScoringRun struct {
	ScoringRunSummary
	Boards map[string][]ScoringRow      `json:"boards"`
	States map[string]ScoringBoardState `json:"board_states"`
	Symbol string                       `json:"symbol"`
	Name   string                       `json:"name"`
	// RequiredBuyFactors is the authoritative required-factor set recorded
	// with the run for the entry boards. Runs stored before the policy
	// recorded it leave this empty, and the denominator is then unknown.
	RequiredBuyFactors []string          `json:"required_buy_factors"`
	LevelPlan          *ScoringLevelPlan `json:"level_plan"`
	LevelPlanReason    string            `json:"level_plan_reason"`
}

// ScoringLevelPlan is the read-only plan recorded with a symbol detail.
type ScoringLevelPlan struct {
	State           string   `json:"state"`
	MockOnly        bool     `json:"mock_only"`
	ReasonCode      string   `json:"reason_code"`
	RationaleCodes  []string `json:"rationale_codes"`
	QuoteCurrency   string   `json:"quote_currency"`
	BuyLimitPrice   *string  `json:"buy_limit_price"`
	BuyMaxPrice     *string  `json:"buy_max_price"`
	SellTargetPrice *string  `json:"sell_target_price"`
	StopPrice       *string  `json:"stop_price"`
	ValidUntil      *string  `json:"valid_until"`
}

type ScoringBoardState struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
}

type ScoringRow struct {
	Symbol                   string                   `json:"symbol"`
	Name                     string                   `json:"name"`
	Rank                     *int                     `json:"rank"`
	BuyStrength              string                   `json:"buy_strength"`
	ReduceBasis              string                   `json:"reduce_basis"`
	FundingPriority          string                   `json:"funding_priority"`
	ShortStrength            string                   `json:"short_strength"`
	Readiness                string                   `json:"data_readiness"`
	ReadinessReason          string                   `json:"data_readiness_unknown_reason"`
	ExclusionReason          string                   `json:"exclusion_reason"`
	ScoreReason              string                   `json:"score_unavailable_reason"`
	ReduceReason             string                   `json:"reduce_basis_unknown_reason"`
	HoldingsOldestObservedAt *time.Time               `json:"holdings_oldest_observed_at"`
	Factors                  map[string]ScoringFactor `json:"factors"`
}

type ScoringFactor struct {
	Usage       string              `json:"usage"`
	UsageReason string              `json:"usage_reason"`
	Reason      string              `json:"reason"`
	Percentile  string              `json:"percentile"`
	Observation *ScoringObservation `json:"observation"`
}

type ScoringObservation struct {
	Value           string    `json:"value"`
	Source          string    `json:"source"`
	EventAt         time.Time `json:"event_at"`
	FirstObservedAt time.Time `json:"first_observed_at"`
}

func validateScoringRun(run ScoringRun, err error, market, id string) (ScoringRun, error) {
	if err != nil {
		return ScoringRun{}, err
	}
	if !run.ScoringRunSummary.valid() || !strings.EqualFold(run.ID, id) ||
		run.Boards["buy"] == nil || run.Boards["sell"] == nil {
		return ScoringRun{}, scoringSchemaError()
	}
	if run.Market != market {
		return ScoringRun{}, &CallError{Code: ErrorCodeFeatureOff, Status: 404}
	}
	for name, rows := range run.Boards {
		if run.States != nil {
			switch run.States[name].State {
			case "ranked", "held", "empty", "unavailable", "not_applicable":
			default:
				return ScoringRun{}, scoringSchemaError()
			}
		}
		for _, row := range rows {
			if !ValidSymbol(row.Symbol) || row.Factors == nil {
				return ScoringRun{}, scoringSchemaError()
			}
			for _, factor := range row.Factors {
				switch factor.Usage {
				case "", "used", "present_but_stale", "missing":
				default:
					return ScoringRun{}, scoringSchemaError()
				}
				if o := factor.Observation; o != nil && (o.Source == "" || o.EventAt.IsZero() || o.FirstObservedAt.IsZero()) {
					return ScoringRun{}, scoringSchemaError()
				}
			}
		}
	}
	return run, nil
}
