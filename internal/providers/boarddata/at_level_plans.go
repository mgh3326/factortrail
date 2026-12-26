package boarddata

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mgh3326/factortrail/internal/markettime"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const levelPlanSelect = `
	level_plans.id,
	level_plans.batch_id,
	level_plans.market,
	level_plans.symbol,
	level_plans.plan_version,
	level_plans.state,
	level_plans.reason_code,
	level_plans.rationale_codes,
	level_plans.quote_currency,
	level_plans.quantity::text AS quantity,
	level_plans.notional::text AS notional,
	level_plans.sell_target_price::text AS sell_target_price,
	level_plans.stop_price::text AS stop_price,
	level_plans.invalidation_price::text AS invalidation_price,
	level_plans.valid_until,
	level_plans.budget::text AS budget,
	level_plans.budget_source,
	level_plans.data_cutoff,
	level_plans.last_bar_at,
	level_plans.mock_only,
	level_plans.atr::text AS atr,
	level_plans.support_price::text AS support_price,
	level_plans.resistance_price::text AS resistance_price,
	level_plans.reason_detail,
	level_plans.input_sha256,
	level_plans.buy_limit_price::text AS buy_limit_price,
	level_plans.buy_max_price::text AS buy_max_price,
	COALESCE(CAST(level_plans.scoring_run_id AS text), level_plans.inputs->>'scoring_run_id') AS scoring_run_id,
	level_plans.session,
	level_plans.venue,
	level_plans.account_type,
	level_plans.side,
	level_plans.rule_version,
	level_plans.horizon,
	level_plans.trigger_kind,
	COALESCE(level_plans.trigger_params::text, '') AS trigger_params,
	level_plans.price_method,
	level_plans.price_lower::text AS price_lower,
	level_plans.price_upper::text AS price_upper,
	COALESCE(level_plans.price_params::text, '') AS price_params,
	level_plans.judgement,
	level_plans.thesis_state,
	level_plans.next_review_date,
	level_plans.inputs->>'scoring_board' AS scoring_board,
	level_plans.inputs->>'scoring_row_kind' AS scoring_row_kind,
	COALESCE((level_plans.inputs->'held')::text, '') AS held`

type levelPlanRow struct {
	ID            int64
	BatchID       int64
	Market        string
	Symbol        string
	PlanVersion   int64
	State         string
	ReasonCode    *string
	Rationale     []string
	QuoteCurrency string
	Quantity      *string
	Notional      *string
	SellTarget    *string
	StopPrice     *string
	Invalidation  *string
	ValidUntil    *time.Time
	Budget        string
	BudgetSource  string
	DataCutoff    time.Time
	LastBarAt     *time.Time
	MockOnly      bool
	Atr           *string
	Support       *string
	Resistance    *string
	ReasonDetail  *string
	InputSHA256   string
	BuyLimit      *string
	BuyMax        *string
	ScoringRunID  *string
	Session       *string
	Venue         *string
	AccountType   *string
	Side          *string
	RuleVersion   *string
	Horizon       *string
	TriggerKind   *string
	TriggerParams string
	PriceMethod   *string
	PriceLower    *string
	PriceUpper    *string
	PriceParams   string
	Judgement     *string
	ThesisState   *string
	NextReview    *time.Time
	ScoringBoard  *string
	ScoringKind   *string
	Held          string

	RulesVersion  string
	ObservedAt    time.Time
	BatchCutoffAt time.Time
}

func (r *levelPlanRow) baseDest() []any {
	return []any{
		&r.ID, &r.BatchID, &r.Market, &r.Symbol, &r.PlanVersion, &r.State,
		&r.ReasonCode, &r.Rationale, &r.QuoteCurrency, &r.Quantity, &r.Notional,
		&r.SellTarget, &r.StopPrice, &r.Invalidation, &r.ValidUntil, &r.Budget,
		&r.BudgetSource, &r.DataCutoff, &r.LastBarAt, &r.MockOnly, &r.Atr,
		&r.Support, &r.Resistance, &r.ReasonDetail, &r.InputSHA256, &r.BuyLimit,
		&r.BuyMax, &r.ScoringRunID, &r.Session, &r.Venue, &r.AccountType,
		&r.Side, &r.RuleVersion, &r.Horizon, &r.TriggerKind, &r.TriggerParams,
		&r.PriceMethod, &r.PriceLower, &r.PriceUpper, &r.PriceParams,
		&r.Judgement, &r.ThesisState, &r.NextReview, &r.ScoringBoard,
		&r.ScoringKind, &r.Held,
	}
}

type levelPlanV2Fields struct {
	Session       string
	Venue         string
	AccountType   string
	Side          string
	RuleVersion   string
	Horizon       string
	TriggerKind   *string
	TriggerParams map[string]string
	PriceMethod   *string
	PriceLower    *string
	PriceUpper    *string
	PriceParams   map[string]string
	Judgement     *string
	ThesisState   *string
	NextReview    *string
}

func (f levelPlanV2Fields) trigger() *autotrader.PlanTrigger {
	if f.TriggerKind == nil {
		return nil
	}
	return &autotrader.PlanTrigger{Kind: *f.TriggerKind, Params: f.TriggerParams}
}

func (f levelPlanV2Fields) orderPrice() *autotrader.PlanOrderPrice {
	if f.PriceMethod == nil {
		return nil
	}
	return &autotrader.PlanOrderPrice{
		Method:     *f.PriceMethod,
		LowerBound: plainValue(f.PriceLower),
		UpperBound: plainValue(f.PriceUpper),
		Params:     f.PriceParams,
	}
}

func (f levelPlanV2Fields) longHorizon() *autotrader.PlanLongHorizon {
	if f.Horizon != "long" {
		return nil
	}
	return &autotrader.PlanLongHorizon{
		Judgement:      f.Judgement,
		ThesisState:    derefString(f.ThesisState),
		NextReviewDate: derefString(f.NextReview),
	}
}

var planVenues = map[string]string{
	"kr": "KRX", "kr_nxt": "NXT", "us": "US", "us_day": "US_DAY",
	"upbit": "UPBIT", "binance": "BINANCE",
}

func planSession(market string, cutoff time.Time) string {
	switch market {
	case "kr":
		return "krx_regular"
	case "kr_nxt":
		local := cutoff.In(markettime.KST)
		if local.Hour()*60+local.Minute() < 8*60+50 {
			return "nxt_pre"
		}
		return "nxt_after"
	case "us":
		return "us_regular"
	case "us_day":
		return "us_day"
	case "upbit", "binance":
		return "crypto_24h"
	}
	return ""
}

func planAccountType(market string, mockOnly bool) string {
	if !mockOnly {
		return "live"
	}
	if market == "binance" {
		return "demo"
	}
	return "mock"
}

func decodeStringMap(raw string) map[string]string {
	if raw == "" {
		return nil
	}
	var values map[string]string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil
	}
	return values
}

func v2Fields(row levelPlanRow, market string, cutoff time.Time, batchRulesVersion string) levelPlanV2Fields {
	if row.Side == nil {
		active := row.State == "active"
		var triggerKind *string
		var triggerParams map[string]string
		if active {
			kind := "price_at_or_below"
			triggerKind = &kind
			if row.BuyLimit != nil {
				triggerParams = map[string]string{"price": normalizeDecimal(*row.BuyLimit)}
			}
		}
		var priceMethod *string
		var lower, upper *string
		if active {
			method := "limit_zone"
			priceMethod = &method
			lower = plainPtr(row.BuyLimit)
			upper = plainPtr(row.BuyMax)
		}
		return levelPlanV2Fields{
			Session:       planSession(market, cutoff),
			Venue:         planVenues[market],
			AccountType:   planAccountType(market, row.MockOnly),
			Side:          "buy",
			RuleVersion:   batchRulesVersion,
			Horizon:       "short",
			TriggerKind:   triggerKind,
			TriggerParams: triggerParams,
			PriceMethod:   priceMethod,
			PriceLower:    lower,
			PriceUpper:    upper,
		}
	}
	var nextReview *string
	if row.NextReview != nil {
		value := pyDate(*row.NextReview)
		nextReview = &value
	}
	return levelPlanV2Fields{
		Session:       derefString(row.Session),
		Venue:         derefString(row.Venue),
		AccountType:   derefString(row.AccountType),
		Side:          derefString(row.Side),
		RuleVersion:   derefString(row.RuleVersion),
		Horizon:       derefString(row.Horizon),
		TriggerKind:   row.TriggerKind,
		TriggerParams: decodeStringMap(row.TriggerParams),
		PriceMethod:   row.PriceMethod,
		PriceLower:    plainPtr(row.PriceLower),
		PriceUpper:    plainPtr(row.PriceUpper),
		PriceParams:   decodeStringMap(row.PriceParams),
		Judgement:     row.Judgement,
		ThesisState:   row.ThesisState,
		NextReview:    nextReview,
	}
}

type levelPlanBatchRow struct {
	ID             int64
	Market         string
	ObservedAt     time.Time
	CutoffAt       time.Time
	SessionDate    string
	RulesVersion   string
	Params         []byte
	WatchlistState string
	Warnings       []string
	PlanCount      int64
}

// LevelPlansV2 reads the newest live batch's rows for one symbol in the v2
// shape, matching GET /trading/api/level-plans/v2?market=&symbol=.
func (p *Postgres) LevelPlansV2(ctx context.Context, market, symbol string) (autotrader.PlanBatch, error) {
	if !autotrader.ValidPlanMarket(market) || !autotrader.ValidSymbol(symbol) {
		return autotrader.PlanBatch{}, orderValidationError()
	}
	var batch autotrader.PlanBatch
	err := p.readAT(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var row levelPlanBatchRow
		err := tx.QueryRow(ctx, `
			SELECT id, market, observed_at, cutoff_at, session_date::text, rules_version,
			       params, watchlist_state, warnings, plan_count
			  FROM public.level_plan_batches
			 WHERE market = $1
			   AND params ->> 'account' IS DISTINCT FROM 'kis_mock'
			 ORDER BY observed_at DESC, id DESC
			 LIMIT 1`, market).Scan(
			&row.ID, &row.Market, &row.ObservedAt, &row.CutoffAt, &row.SessionDate,
			&row.RulesVersion, &row.Params, &row.WatchlistState, &row.Warnings, &row.PlanCount)
		if err == pgx.ErrNoRows {
			batch = autotrader.PlanBatch{NoBatch: true, Market: market}
			return nil
		}
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+levelPlanSelect+`
			FROM public.level_plans
			WHERE batch_id = $1
			  AND (CAST($2 AS text) IS NULL OR state = CAST($2 AS text))
			  AND (CAST($3 AS text) IS NULL OR symbol = CAST($3 AS text))
			ORDER BY symbol`, row.ID, nil, symbol)
		if err != nil {
			return err
		}
		defer rows.Close()
		plans := make([]autotrader.PlanRow, 0)
		for rows.Next() {
			var plan levelPlanRow
			if err := rows.Scan(plan.baseDest()...); err != nil {
				return err
			}
			if plan.ID <= 0 || plan.Symbol != symbol {
				return orderSchemaMismatchError()
			}
			plans = append(plans, planRowV2(plan, market, row.CutoffAt, row.RulesVersion))
		}
		if err := rows.Err(); err != nil {
			return err
		}
		batch = autotrader.PlanBatch{
			Market:      market,
			BatchID:     row.ID,
			SessionDate: row.SessionDate,
			CutoffAt:    pyTime(row.CutoffAt),
			Plans:       plans,
		}
		return nil
	})
	if err != nil {
		return autotrader.PlanBatch{}, orderReadError(ctx, err)
	}
	return batch, nil
}

func planRowV2(row levelPlanRow, market string, cutoff time.Time, batchRulesVersion string) autotrader.PlanRow {
	fields := v2Fields(row, market, cutoff, batchRulesVersion)
	plan := autotrader.PlanRow{
		PlanID:            row.ID,
		PlanVersion:       row.PlanVersion,
		Symbol:            row.Symbol,
		State:             row.State,
		ReasonCode:        row.ReasonCode,
		Side:              fields.Side,
		Session:           fields.Session,
		Venue:             fields.Venue,
		AccountType:       fields.AccountType,
		QuoteCurrency:     row.QuoteCurrency,
		MockOnly:          row.MockOnly,
		Quantity:          plainPtr(row.Quantity),
		Notional:          plainPtr(row.Notional),
		Expiry:            pyTimePtr(row.ValidUntil),
		InvalidationPrice: plainPtr(row.Invalidation),
		StopPrice:         plainPtr(row.StopPrice),
		SellTargetPrice:   plainPtr(row.SellTarget),
	}
	if fields.PriceMethod != nil {
		plan.OrderPrice = &struct {
			LowerBound string `json:"lower_bound"`
			UpperBound string `json:"upper_bound"`
		}{plainValue(fields.PriceLower), plainValue(fields.PriceUpper)}
	}
	return plan
}

func (p *Postgres) readDerivedForRun(ctx context.Context, tx pgx.Tx, market, runID string, symbols []string) ([]autotrader.DerivedLevelPlan, error) {
	if len(symbols) == 0 {
		return []autotrader.DerivedLevelPlan{}, nil
	}
	sort.Strings(symbols)
	rows, err := tx.Query(ctx, `SELECT `+levelPlanSelect+`,
		       b.rules_version, b.observed_at, b.cutoff_at AS batch_cutoff_at
		  FROM public.level_plans
		  JOIN public.level_plan_batches b
		    ON b.id = level_plans.batch_id AND b.market = level_plans.market
		 WHERE level_plans.market = $1
		   AND level_plans.inputs->>'scoring_run_id' = $2
		   AND b.params ->> 'account' IS DISTINCT FROM 'kis_mock'
		   AND level_plans.symbol = ANY($3::text[])
		 ORDER BY level_plans.symbol, COALESCE(level_plans.side, 'buy'),
		          b.observed_at DESC, level_plans.plan_version DESC`, market, runID, symbols)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	plans := make([]autotrader.DerivedLevelPlan, 0)
	for rows.Next() {
		var row levelPlanRow
		dest := append(row.baseDest(), &row.RulesVersion, &row.ObservedAt, &row.BatchCutoffAt)
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		plan, err := derivedPlanV2(row, market, runID)
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return plans, nil
}

func derivedPlanV2(row levelPlanRow, market, runID string) (autotrader.DerivedLevelPlan, error) {
	fields := v2Fields(row, market, row.BatchCutoffAt, row.RulesVersion)
	rationale := row.Rationale
	if rationale == nil {
		rationale = []string{}
	}
	var held *autotrader.PlanHeld
	if row.Held != "" {
		var value autotrader.PlanHeld
		if err := json.Unmarshal([]byte(row.Held), &value); err != nil {
			return autotrader.DerivedLevelPlan{}, autotrader.ScoringSchemaMismatch()
		}
		held = &value
	}
	budget := row.Budget
	plan := autotrader.DerivedLevelPlan{
		Symbol:             row.Symbol,
		PlanVersion:        int(row.PlanVersion),
		State:              row.State,
		ReasonCode:         row.ReasonCode,
		RationaleCodes:     rationale,
		QuoteCurrency:      row.QuoteCurrency,
		BuyLimitPrice:      row.BuyLimit,
		BuyMaxPrice:        row.BuyMax,
		Quantity:           row.Quantity,
		Notional:           row.Notional,
		SellTargetPrice:    row.SellTarget,
		StopPrice:          row.StopPrice,
		InvalidationPrice:  row.Invalidation,
		ValidUntil:         pyTimePtr(row.ValidUntil),
		Budget:             budget,
		BudgetSource:       row.BudgetSource,
		DataCutoff:         pyTime(row.DataCutoff),
		LastBarAt:          pyTimePtr(row.LastBarAt),
		MockOnly:           row.MockOnly,
		Atr:                row.Atr,
		SupportPrice:       row.Support,
		ResistancePrice:    row.Resistance,
		ReasonDetail:       row.ReasonDetail,
		InputSHA256:        row.InputSHA256,
		Market:             market,
		RulesVersion:       row.RulesVersion,
		ObservedAt:         pyZTime(row.ObservedAt),
		ScoringRunID:       runID,
		DerivedAfterCutoff: true,
		PlanID:             int64Ptr(row.ID),
		BatchID:            int64Ptr(row.BatchID),
		Side:               stringPtr(fields.Side),
		Horizon:            stringPtr(fields.Horizon),
		RowKind:            row.ScoringKind,
		AccountType:        row.AccountType,
		ScoringBoard:       row.ScoringBoard,
		ScoringRowKind:     row.ScoringKind,
		Trigger:            fields.trigger(),
		OrderPrice:         fields.orderPrice(),
		LongHorizon:        fields.longHorizon(),
		Held:               held,
	}
	return plan, nil
}

func int64Ptr(value int64) *int64 { return &value }

func stringPtr(value string) *string { return &value }

func (p *Postgres) readPointInTimePlan(ctx context.Context, tx pgx.Tx, run autotrader.ScoringRunSummary, planMarket, unavailable, symbol string) (*autotrader.ScoringLevelPlan, string, error) {
	if unavailable != "" {
		return nil, unavailable, nil
	}
	if planMarket == "" {
		return nil, "", nil
	}
	var state string
	var mockOnly bool
	var reasonCode *string
	var rationale []string
	var quoteCurrency string
	var buyLimit, buyMax, sellTarget, stopPrice *string
	var validUntil *time.Time
	err := tx.QueryRow(ctx, `
		SELECT level_plans.state, level_plans.mock_only, level_plans.reason_code,
		       level_plans.rationale_codes, level_plans.quote_currency,
		       level_plans.buy_limit_price::text, level_plans.buy_max_price::text,
		       level_plans.sell_target_price::text, level_plans.stop_price::text,
		       level_plans.valid_until
		  FROM public.level_plans
		  JOIN public.level_plan_batches b
		    ON b.id = level_plans.batch_id AND b.market = level_plans.market
		 WHERE level_plans.market = $1 AND level_plans.symbol = $2
		   AND level_plans.side IS DISTINCT FROM 'reduce'
		   AND b.cutoff_at <= $3 AND level_plans.data_cutoff <= $3
		   AND b.observed_at <= $3
		   AND b.params ->> 'account' IS DISTINCT FROM 'kis_mock'
		   AND CASE WHEN current_setting('track_commit_timestamp') = 'on'
		            THEN pg_xact_commit_timestamp(level_plans.xmin) <= $3
		            ELSE false END
		 ORDER BY b.observed_at DESC, level_plans.plan_version DESC
		 LIMIT 1`, planMarket, symbol, run.CutoffAt).Scan(
		&state, &mockOnly, &reasonCode, &rationale, &quoteCurrency,
		&buyLimit, &buyMax, &sellTarget, &stopPrice, &validUntil)
	if err == pgx.ErrNoRows {
		return nil, "no_plan_proven_at_cutoff", nil
	}
	if err != nil {
		return nil, "", err
	}
	plan := scoringLevelPlanFromFields(state, mockOnly, reasonCode, rationale, quoteCurrency,
		buyLimit, buyMax, sellTarget, stopPrice, validUntil)
	return plan, "", nil
}

func scoringLevelPlanFromFields(state string, mockOnly bool, reasonCode *string, rationale []string, quoteCurrency string, buyLimit, buyMax, sellTarget, stopPrice *string, validUntil *time.Time) *autotrader.ScoringLevelPlan {
	if rationale == nil {
		rationale = []string{}
	}
	return &autotrader.ScoringLevelPlan{
		State:           state,
		MockOnly:        mockOnly,
		ReasonCode:      derefString(reasonCode),
		RationaleCodes:  rationale,
		QuoteCurrency:   quoteCurrency,
		BuyLimitPrice:   buyLimit,
		BuyMaxPrice:     buyMax,
		SellTargetPrice: sellTarget,
		StopPrice:       stopPrice,
		ValidUntil:      pyTimePtr(validUntil),
	}
}
