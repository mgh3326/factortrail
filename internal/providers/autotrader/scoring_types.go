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
	// PolicyVersion is the scoring policy that stored the run.
	PolicyVersion    string                      `json:"policy_version"`
	FactorValidation map[string]FactorValidation `json:"factor_validation"`
	LevelPlan        *ScoringLevelPlan           `json:"level_plan"`
	LevelPlanReason  string                      `json:"level_plan_reason"`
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

// DerivedLevelPlan is the run-derived plan attached to a board row (hk 7906).
// It is derived evidence built from a stored scoring run, not point-in-time
// evidence: every field keeps the provider's exact decimal string (no float).
// Unknown JSON fields are ignored so a compatible upstream extension still
// decodes. Field names follow candidate-scoring v1 DerivedLevelPlan at the
// pinned commit.
type DerivedLevelPlan struct {
	Inputs             DerivedLevelPlanInputs `json:"inputs"`
	Symbol             string                 `json:"symbol"`
	PlanVersion        int                    `json:"plan_version"`
	State              string                 `json:"state"`
	ReasonCode         *string                `json:"reason_code"`
	RationaleCodes     []string               `json:"rationale_codes"`
	QuoteCurrency      string                 `json:"quote_currency"`
	BuyLimitPrice      *string                `json:"buy_limit_price"`
	BuyMaxPrice        *string                `json:"buy_max_price"`
	Quantity           *string                `json:"quantity"`
	Notional           *string                `json:"notional"`
	SellTargetPrice    *string                `json:"sell_target_price"`
	StopPrice          *string                `json:"stop_price"`
	InvalidationPrice  *string                `json:"invalidation_price"`
	ValidUntil         *string                `json:"valid_until"`
	Budget             string                 `json:"budget"`
	BudgetSource       string                 `json:"budget_source"`
	DataCutoff         string                 `json:"data_cutoff"`
	LastBarAt          *string                `json:"last_bar_at"`
	MockOnly           bool                   `json:"mock_only"`
	Atr                *string                `json:"atr"`
	SupportPrice       *string                `json:"support_price"`
	ResistancePrice    *string                `json:"resistance_price"`
	ReasonDetail       *string                `json:"reason_detail"`
	InputSHA256        string                 `json:"input_sha256"`
	Market             string                 `json:"market"`
	RulesVersion       string                 `json:"rules_version"`
	ObservedAt         string                 `json:"observed_at"`
	ScoringRunID       string                 `json:"scoring_run_id"`
	DerivedAfterCutoff bool                   `json:"derived_after_cutoff"`
}

// DerivedLevelPlanInputs identifies the scoring row selected to build the
// plan. An empty kind is from older plans and means new_entry.
type DerivedLevelPlanInputs struct {
	ScoringRowKind string `json:"scoring_row_kind"`
}

type ScoringBoardState struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
}

type ScoringRow struct {
	// RowKind is the buy-board judgement kind (new_entry or add_on); empty for
	// rows stored before the key existed and on the other boards.
	RowKind                  string                       `json:"row_kind"`
	AddOnEvidence            map[string]any               `json:"add_on_evidence"`
	Symbol                   string                       `json:"symbol"`
	Name                     string                       `json:"name"`
	Rank                     *int                         `json:"rank"`
	BuyStrength              string                       `json:"buy_strength"`
	ReduceBasis              string                       `json:"reduce_basis"`
	FundingPriority          string                       `json:"funding_priority"`
	ShortStrength            string                       `json:"short_strength"`
	Readiness                string                       `json:"data_readiness"`
	ReadinessReason          string                       `json:"data_readiness_unknown_reason"`
	ExclusionReason          string                       `json:"exclusion_reason"`
	ScoreReason              string                       `json:"score_unavailable_reason"`
	ReduceReason             string                       `json:"reduce_basis_unknown_reason"`
	HoldingsOldestObservedAt *time.Time                   `json:"holdings_oldest_observed_at"`
	Factors                  map[string]ScoringFactor     `json:"factors"`
	ProvisionalFactors       map[string]ProvisionalFactor `json:"provisional_factors"`
	// DerivedLevelPlan is the newest plan built from this run, nil when no
	// build has used the run yet. DerivedLevelPlanReason says why (closed:
	// no_plan_for_run, plan_product_unsupported, source_unavailable).
	DerivedLevelPlan       *DerivedLevelPlan `json:"derived_level_plan"`
	DerivedLevelPlanReason string            `json:"derived_level_plan_reason"`
}

type ScoringFactor struct {
	Usage           string              `json:"usage"`
	UsageReason     string              `json:"usage_reason"`
	Reason          string              `json:"reason"`
	Percentile      string              `json:"percentile"`
	ValidationState string              `json:"validation_state"`
	Observation     *ScoringObservation `json:"observation"`
}

type FactorValidation struct {
	ValidationState          string  `json:"validation_state"`
	Source                   string  `json:"source"`
	SourceState              string  `json:"source_state"`
	SourceReason             string  `json:"source_reason"`
	FirstStoredSession       *string `json:"first_stored_session"`
	FirstStoredSessionReason string  `json:"first_stored_session_reason"`
}

type ProvisionalFactor struct {
	State  string  `json:"state"`
	Reason string  `json:"reason"`
	Value  *string `json:"value"`
	Weight *string `json:"weight"`
	Source string  `json:"source"`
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
