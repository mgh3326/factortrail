package boarddata

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const (
	planV1RuleVersion     = "level-plan-v1"
	planV2RuleVersion     = "level-plan-v2-rule-1"
	planStrategyPrefix    = "level_plan."
	registryDefaultBudget = "1500000"
)

var planMarketsForRegistry = map[string][]string{
	"kr":      {"kr", "kr_nxt"},
	"us":      {"us"},
	"us_day":  {"us_day"},
	"upbit":   {"upbit"},
	"binance": {"binance"},
}

var knownPlanMarket = map[string]bool{
	"kr": true, "kr_nxt": true, "us": true, "us_day": true, "upbit": true, "binance": true,
}

var mockArms = map[string]bool{"full_score": true, "price_only": true}

// StrategyList reads the strategy registry list from the append-only stage
// events table (strategy_registry_current is a view the reader is not granted).
func (p *Postgres) StrategyList(ctx context.Context) ([]autotrader.Strategy, error) {
	var list []autotrader.Strategy
	err := p.readAT(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT s.strategy_id, s.stage, s.code_sha, s.markets, s.version,
			       (SELECT jsonb_agg(to_jsonb(e) - 'strategy_id' ORDER BY e.version DESC)
			          FROM public.strategy_stage_events e
			         WHERE e.strategy_id = s.strategy_id) AS history
			  FROM (
			        SELECT DISTINCT ON (strategy_id)
			               strategy_id, stage, code_sha, markets, version
			          FROM public.strategy_stage_events
			         ORDER BY strategy_id, version DESC
			  ) s
			 ORDER BY s.strategy_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		list = make([]autotrader.Strategy, 0)
		for rows.Next() {
			var st autotrader.Strategy
			var markets []string
			var historyRaw []byte
			if err := rows.Scan(&st.StrategyID, &st.Stage, &st.CodeSHA, &markets, &st.Version, &historyRaw); err != nil {
				return err
			}
			var history []autotrader.StrategyStageEvent
			if err := json.Unmarshal(historyRaw, &history); err != nil {
				return strategySchemaMismatchError()
			}
			if history == nil {
				history = []autotrader.StrategyStageEvent{}
			}
			st.Markets = markets
			st.History = history
			st.Budget = autotrader.StrategyBudget{MarketKRW: "", DefaultSymbolKRW: registryDefaultBudget}
			list = append(list, st)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, strategyReadError(ctx, err)
	}
	if err := autotrader.ValidateStrategyList(list); err != nil {
		return nil, err
	}
	return list, nil
}

// StrategyActivity reads the registry row copies plus the board-shown activity
// sources the board reader can read directly: planned_orders and
// level_plan_watch_reasons. Sources that come from other ledgers stay on the
// HTTP activity route (merged by the caller) and are reported here as
// upstream_http placeholders.
func (p *Postgres) StrategyActivity(ctx context.Context, strategyID string) (autotrader.StrategyActivity, error) {
	var activity autotrader.StrategyActivity
	if !autotrader.ValidStrategyID(strategyID) {
		return activity, &autotrader.StrategyRefusal{Code: "validation_error"}
	}
	err := p.readAT(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var stage string
		var markets []string
		var historyRaw []byte
		err := tx.QueryRow(ctx, `
			SELECT s.strategy_id, s.stage, s.markets,
			       (SELECT jsonb_agg(to_jsonb(e) - 'strategy_id' ORDER BY e.version DESC)
			          FROM public.strategy_stage_events e
			         WHERE e.strategy_id = s.strategy_id) AS history
			  FROM (
			        SELECT DISTINCT ON (strategy_id) strategy_id, stage, markets
			          FROM public.strategy_stage_events
			         WHERE strategy_id = $1
			         ORDER BY strategy_id, version DESC
			  ) s`, strategyID).Scan(&strategyID, &stage, &markets, &historyRaw)
		if err == pgx.ErrNoRows {
			return &autotrader.StrategyRefusal{Code: "strategy_not_found", Status: http.StatusNotFound}
		}
		if err != nil {
			return err
		}
		var history []autotrader.StrategyStageEvent
		if err := json.Unmarshal(historyRaw, &history); err != nil {
			return strategySchemaMismatchError()
		}
		if history == nil {
			history = []autotrader.StrategyStageEvent{}
		}
		planMarkets := registryPlanMarkets(markets)
		_, e1Strategies := planScope(strategyID)
		_ = e1Strategies

		sources := map[string]autotrader.StrategyActivitySource{}
		for _, name := range httpStrategyActivitySources {
			sources[name] = autotrader.StrategyActivitySource{Available: false, Reason: "upstream_http"}
		}
		sources["level_plan_executor_refusals"] = autotrader.StrategyActivitySource{Available: false, Reason: "not_persisted"}
		sources["stratrun_shadow_decisions"] = autotrader.StrategyActivitySource{Available: false, Reason: "not_persisted"}

		watchReasons := []autotrader.StrategyActivityRow{}
		if len(planMarkets) == 0 {
			sources["level_plan_watch_reasons"] = autotrader.StrategyActivitySource{Available: true}
		} else {
			available, rows, err := readStrategySource(ctx, tx, func(sub pgx.Tx) ([]autotrader.StrategyActivityRow, error) {
				return readWatchReasons(ctx, sub, planMarkets)
			})
			if !available {
				sources["level_plan_watch_reasons"] = autotrader.StrategyActivitySource{Available: false, Reason: strategySourceReason(err)}
			} else {
				sources["level_plan_watch_reasons"] = autotrader.StrategyActivitySource{Available: true}
				watchReasons = rows
			}
		}
		if watchReasons == nil {
			watchReasons = []autotrader.StrategyActivityRow{}
		}

		plannedOrders := []autotrader.StrategyActivityRow{}
		ruleVersions, _ := planScope(strategyID)
		if len(planMarkets) == 0 || len(ruleVersions) == 0 {
			sources["planned_orders"] = autotrader.StrategyActivitySource{Available: true}
		} else {
			available, rows, err := readStrategySource(ctx, tx, func(sub pgx.Tx) ([]autotrader.StrategyActivityRow, error) {
				return readPlannedOrders(ctx, sub, planMarkets, ruleVersions, 21)
			})
			if !available {
				sources["planned_orders"] = autotrader.StrategyActivitySource{Available: false, Reason: strategySourceReason(err)}
			} else {
				truncated := make([]string, 0)
				kept := make([]autotrader.StrategyActivityRow, 0)
				seenCut := map[string]bool{}
				for _, row := range rows {
					rank := rawRank(row)
					if rank > 20 {
						market := rawStringValue(row, "market")
						if !seenCut[market] {
							seenCut[market] = true
							truncated = append(truncated, market)
						}
						continue
					}
					delete(row, "market_rank")
					kept = append(kept, row)
				}
				sort.Strings(truncated)
				plannedOrders = kept
				sources["planned_orders"] = autotrader.StrategyActivitySource{Available: true, TruncatedMarkets: truncated}
			}
		}
		if plannedOrders == nil {
			plannedOrders = []autotrader.StrategyActivityRow{}
		}

		activity = autotrader.StrategyActivity{
			StrategyID: strategyID,
			Stage:      stage,
			History:    history,
			Status:     strategyStatusForStage(stage),
			Signals:    []autotrader.StrategyActivityRow{},
			Fills:      []autotrader.StrategyActivityRow{},
			WhyNotBought: map[string][]autotrader.StrategyActivityRow{
				"level_plan_watch_reasons": watchReasons,
				"executor_refusals":        {},
			},
			NextReviewDate:    nil,
			Sources:           sources,
			PlannedOrders:     plannedOrders,
			ExecutionChildren: []autotrader.StrategyActivityRow{},
		}
		return nil
	})
	if err != nil {
		return autotrader.StrategyActivity{}, strategyReadError(ctx, err)
	}
	if err := autotrader.ValidateStrategyActivity(activity, strategyID); err != nil {
		return autotrader.StrategyActivity{}, err
	}
	return activity, nil
}

// MergeStrategyActivity keeps the directly read search-plan sources and takes
// the remaining, non-portable activity sources from the HTTP activity answer.
func MergeStrategyActivity(base, remote autotrader.StrategyActivity) autotrader.StrategyActivity {
	merged := base
	merged.Signals = remote.Signals
	merged.Fills = remote.Fills
	merged.ExecutionChildren = remote.ExecutionChildren
	merged.NextReviewDate = remote.NextReviewDate
	sources := make(map[string]autotrader.StrategyActivitySource, len(remote.Sources)+4)
	for name, source := range remote.Sources {
		sources[name] = source
	}
	for _, name := range []string{"planned_orders", "level_plan_watch_reasons", "level_plan_executor_refusals", "stratrun_shadow_decisions"} {
		if source, ok := base.Sources[name]; ok {
			sources[name] = source
		}
	}
	merged.Sources = sources
	whyNotBought := make(map[string][]autotrader.StrategyActivityRow, len(remote.WhyNotBought)+2)
	for name, rows := range remote.WhyNotBought {
		whyNotBought[name] = rows
	}
	for _, name := range []string{"level_plan_watch_reasons", "executor_refusals"} {
		if rows, ok := base.WhyNotBought[name]; ok {
			whyNotBought[name] = rows
		}
	}
	merged.WhyNotBought = whyNotBought
	return merged
}

var httpStrategyActivitySources = []string{
	"mock_strategy_orders",
	"kis_mock_signal_ledger",
	"kiwoom_mock_signal_ledger",
	"kis_mock_order_ledger",
	"kiwoom_mock_order_ledger",
	"execution_children",
	"kis_live_p2_nxt_events",
	"kis_us_daymarket_pilot_events",
	"long_horizon_theses",
}

func strategyStatusForStage(stage string) string {
	switch stage {
	case "mock_running":
		return "mock_running"
	case "live":
		return "live_running"
	default:
		return "research"
	}
}

func registryPlanMarkets(markets []string) []string {
	set := map[string]bool{}
	for _, market := range markets {
		if values, ok := planMarketsForRegistry[market]; ok {
			for _, value := range values {
				set[value] = true
			}
		} else if knownPlanMarket[market] {
			set[market] = true
		}
	}
	out := make([]string, 0, len(set))
	for market := range set {
		out = append(out, market)
	}
	sort.Strings(out)
	return out
}

func planScope(strategyID string) ([]string, []string) {
	if strategyID == planV1RuleVersion {
		return []string{planV1RuleVersion, planV2RuleVersion}, []string{
			planStrategyPrefix + planV1RuleVersion, planStrategyPrefix + planV2RuleVersion,
		}
	}
	if !strings.HasPrefix(strategyID, planStrategyPrefix) {
		return nil, []string{strategyID}
	}
	rest := strings.TrimPrefix(strategyID, planStrategyPrefix)
	if strings.HasPrefix(rest, "v1.") {
		arm := strings.TrimPrefix(rest, "v1.")
		if mockArms[arm] {
			return []string{planV1RuleVersion, planV2RuleVersion}, []string{strategyID}
		}
	}
	return []string{rest}, []string{strategyID}
}

func readStrategySource(ctx context.Context, tx pgx.Tx, fn func(pgx.Tx) ([]autotrader.StrategyActivityRow, error)) (bool, []autotrader.StrategyActivityRow, error) {
	sub, err := tx.Begin(ctx)
	if err != nil {
		return false, nil, err
	}
	rows, err := fn(sub)
	if err != nil {
		_ = sub.Rollback(ctx)
		return false, nil, err
	}
	if err := sub.Commit(ctx); err != nil {
		return false, nil, err
	}
	return true, rows, nil
}

func strategySourceReason(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "42501" {
		return "insufficient_privilege"
	}
	return "unavailable"
}

func readWatchReasons(ctx context.Context, tx pgx.Tx, markets []string) ([]autotrader.StrategyActivityRow, error) {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT ON (p.market, p.symbol)
		       p.id AS plan_id, p.market, p.symbol, p.reason_code, p.reason_detail,
		       p.rationale_codes, p.created_at
		  FROM public.level_plan_batches b
		  JOIN public.level_plans p ON p.batch_id = b.id AND p.market = b.market
		 WHERE b.market = ANY($1::text[])
		   AND b.params ->> 'account' IS DISTINCT FROM 'kis_mock'
		   AND p.state = 'watch'
		   AND b.id = (SELECT latest.id FROM public.level_plan_batches latest
		                WHERE latest.market = b.market
		                  AND latest.params ->> 'account' IS DISTINCT FROM 'kis_mock'
		                ORDER BY latest.observed_at DESC, latest.id DESC LIMIT 1)
		 ORDER BY p.market, p.symbol, p.created_at DESC, p.id DESC
		 LIMIT 20`, markets)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]autotrader.StrategyActivityRow, 0)
	for rows.Next() {
		var planID int64
		var market, symbol string
		var reasonCode, reasonDetail *string
		var rationale []string
		var createdAt time.Time
		if err := rows.Scan(&planID, &market, &symbol, &reasonCode, &reasonDetail, &rationale, &createdAt); err != nil {
			return nil, err
		}
		row := autotrader.StrategyActivityRow{
			"plan_id":         rawJSON(planID),
			"market":          rawJSON(market),
			"symbol":          rawJSON(symbol),
			"reason_code":     rawNullableJSON(reasonCode),
			"reason_detail":   rawNullableJSON(reasonDetail),
			"rationale_codes": rawJSON(nonNilSlice(rationale)),
			"created_at":      rawJSON(pyTime(createdAt)),
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func readPlannedOrders(ctx context.Context, tx pgx.Tx, markets, ruleVersions []string, limit int) ([]autotrader.StrategyActivityRow, error) {
	rows, err := tx.Query(ctx, `
		SELECT * FROM (
			SELECT p.id AS plan_id, p.market, p.symbol, p.plan_version, p.side,
			       p.session, p.venue, p.account_type, p.horizon, p.quote_currency,
			       p.price_lower::text AS price_lower, p.price_upper::text AS price_upper,
			       p.buy_limit_price::text AS buy_limit_price, p.quantity::text AS quantity,
			       p.notional::text AS notional, p.sell_target_price::text AS sell_target_price,
			       p.stop_price::text AS stop_price, p.invalidation_price::text AS invalidation_price,
			       p.valid_until, p.mock_only, p.trigger_kind,
			       COALESCE(p.trigger_params::text, '') AS trigger_params,
			       p.price_method, p.rule_version, p.created_at,
			       ROW_NUMBER() OVER (
			           PARTITION BY p.market
			           ORDER BY p.symbol, p.plan_version DESC, p.id DESC
			       ) AS market_rank
			  FROM public.level_plan_batches b
			  JOIN public.level_plans p
			    ON p.batch_id = b.id AND p.market = b.market
			 WHERE b.market = ANY($1::text[])
			   AND b.params ->> 'account' IS DISTINCT FROM 'kis_mock'
			   AND p.state = 'active'
			   AND p.rule_version = ANY($2::text[])
			   AND b.id = (SELECT latest.id FROM public.level_plan_batches latest
			                WHERE latest.market = b.market
			                  AND latest.params ->> 'account' IS DISTINCT FROM 'kis_mock'
			                ORDER BY latest.observed_at DESC, latest.id DESC LIMIT 1)
		) ranked
		 WHERE market_rank <= $3
		 ORDER BY market, market_rank`, markets, ruleVersions, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]autotrader.StrategyActivityRow, 0)
	for rows.Next() {
		var planID, planVersion, marketRank int64
		var market, symbol, quoteCurrency string
		var side, session, venue, accountType, horizon, priceLower, priceUpper,
			buyLimit, quantity, notional, sellTarget, stopPrice, invalidation,
			triggerKind, priceMethod, ruleVersion *string
		var validUntil *time.Time
		var mockOnly bool
		var triggerParams string
		var createdAt time.Time
		if err := rows.Scan(&planID, &market, &symbol, &planVersion, &side,
			&session, &venue, &accountType, &horizon, &quoteCurrency,
			&priceLower, &priceUpper, &buyLimit, &quantity, &notional,
			&sellTarget, &stopPrice, &invalidation, &validUntil, &mockOnly,
			&triggerKind, &triggerParams, &priceMethod, &ruleVersion,
			&createdAt, &marketRank); err != nil {
			return nil, err
		}
		row := autotrader.StrategyActivityRow{
			"plan_id":            rawJSON(planID),
			"market":             rawJSON(market),
			"symbol":             rawJSON(symbol),
			"plan_version":       rawJSON(planVersion),
			"side":               rawNullableJSON(side),
			"session":            rawNullableJSON(session),
			"venue":              rawNullableJSON(venue),
			"account_type":       rawNullableJSON(accountType),
			"horizon":            rawNullableJSON(horizon),
			"quote_currency":     rawJSON(quoteCurrency),
			"price_lower":        rawNullableJSON(priceLower),
			"price_upper":        rawNullableJSON(priceUpper),
			"buy_limit_price":    rawNullableJSON(buyLimit),
			"quantity":           rawNullableJSON(quantity),
			"notional":           rawNullableJSON(notional),
			"sell_target_price":  rawNullableJSON(sellTarget),
			"stop_price":         rawNullableJSON(stopPrice),
			"invalidation_price": rawNullableJSON(invalidation),
			"valid_until":        rawNullableTime(validUntil),
			"mock_only":          rawJSON(mockOnly),
			"trigger_kind":       rawNullableJSON(triggerKind),
			"trigger_params":     rawTriggerParams(triggerParams),
			"price_method":       rawNullableJSON(priceMethod),
			"rule_version":       rawNullableJSON(ruleVersion),
			"created_at":         rawJSON(pyTime(createdAt)),
			"market_rank":        rawJSON(marketRank),
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func rawJSON(value any) json.RawMessage {
	encoded, _ := json.Marshal(value)
	return encoded
}

func rawNullableJSON(value *string) json.RawMessage {
	if value == nil {
		return json.RawMessage("null")
	}
	return rawJSON(*value)
}

func rawNullableTime(value *time.Time) json.RawMessage {
	if value == nil {
		return json.RawMessage("null")
	}
	return rawJSON(pyTime(*value))
}

func rawTriggerParams(raw string) json.RawMessage {
	if raw == "" {
		return json.RawMessage("null")
	}
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return json.RawMessage("null")
	}
	return json.RawMessage(raw)
}

func nonNilSlice(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func rawRank(row autotrader.StrategyActivityRow) int64 {
	raw, ok := row["market_rank"]
	if !ok {
		return 0
	}
	var rank int64
	if err := json.Unmarshal(raw, &rank); err != nil {
		return 0
	}
	return rank
}

func rawStringValue(row autotrader.StrategyActivityRow, key string) string {
	raw, ok := row[key]
	if !ok {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return value
}
