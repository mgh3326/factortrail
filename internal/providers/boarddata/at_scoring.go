package boarddata

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

var scoringBoards = []string{"buy", "sell", "cash_raising", "futures_close", "futures_short"}

var scoringScoreKeys = []string{"buy_strength", "reduce_basis", "funding_priority", "short_strength"}

var scoringScoreKeyForBoard = map[string]string{
	"buy":           "buy_strength",
	"sell":          "reduce_basis",
	"cash_raising":  "funding_priority",
	"futures_close": "reduce_basis",
	"futures_short": "short_strength",
}

var scoringBoardSide = map[string]string{
	"buy":           "buy",
	"sell":          "reduce",
	"cash_raising":  "",
	"futures_close": "",
	"futures_short": "",
}

type scoringFactorValidation struct {
	ValidationState *string `json:"validation_state"`
}

// ScoringLatestRun returns up to one stored run summary for market (the HTTP
// client's LatestRun, served from Postgres).
func (p *Postgres) ScoringLatestRun(ctx context.Context, market string) ([]autotrader.ScoringRunSummary, error) {
	return p.scoringRuns(ctx, market, 1)
}

// ScoringRuns returns up to 100 stored run summaries for market.
func (p *Postgres) ScoringRuns(ctx context.Context, market string) ([]autotrader.ScoringRunSummary, error) {
	return p.scoringRuns(ctx, market, 100)
}

func (p *Postgres) scoringRuns(ctx context.Context, market string, limit int) ([]autotrader.ScoringRunSummary, error) {
	if !autotrader.ValidMarket(market) {
		return nil, scoringValidationError()
	}
	var runs []autotrader.ScoringRunSummary
	err := p.readAT(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, market, venue, session, cutoff_at, stored_at,
			       payload->>'price_basis_at' AS price_basis_at,
			       CASE WHEN COALESCE(payload->>'price_basis_reason', '') <> ''
			            THEN payload->>'price_basis_reason'
			            WHEN COALESCE(payload->>'price_basis_at', '') = ''
			            THEN 'not_recorded'
			            ELSE NULL END AS price_basis_reason
			  FROM review.candidate_scoring_runs
			 WHERE market = $1
			 ORDER BY cutoff_at DESC, stored_at DESC, id DESC
			 LIMIT $2`, market, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		runs = make([]autotrader.ScoringRunSummary, 0, limit)
		for rows.Next() {
			var run autotrader.ScoringRunSummary
			var basis *string
			var reason *string
			if err := rows.Scan(&run.ID, &run.Market, &run.Venue, &run.Session,
				&run.CutoffAt, &run.StoredAt, &basis, &reason); err != nil {
				return err
			}
			if basis != nil && *basis != "" {
				parsed, err := time.Parse(time.RFC3339Nano, *basis)
				if err != nil {
					return autotrader.ScoringSchemaMismatch()
				}
				run.PriceBasisAt = &parsed
			}
			if reason != nil {
				run.PriceBasisReason = *reason
			}
			if !autotrader.ValidScoringRunSummaryForMarket(run, market) {
				return autotrader.ScoringSchemaMismatch()
			}
			runs = append(runs, run)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, scoringReadError(ctx, err)
	}
	if runs == nil || len(runs) > limit {
		return nil, autotrader.ScoringSchemaMismatch()
	}
	return runs, nil
}

// ScoringRun returns one stored run detail with names, derived level plans and
// board states, matching GET /trading/api/candidate-scoring/runs/{id}.
func (p *Postgres) ScoringRun(ctx context.Context, market, id string) (autotrader.ScoringRun, error) {
	var run autotrader.ScoringRun
	if !autotrader.ValidMarket(market) {
		return run, scoringValidationError()
	}
	if !autotrader.ValidRunID(id) {
		return run, scoringValidationError()
	}
	err := p.readAT(ctx, func(ctx context.Context, tx pgx.Tx) error {
		loaded, err := p.scoringRunDetail(ctx, tx, market, id, "")
		if err != nil {
			return err
		}
		run = loaded
		return nil
	})
	if err != nil {
		return autotrader.ScoringRun{}, scoringReadError(ctx, err)
	}
	return run, nil
}

// ScoringSymbol returns one symbol's detail in a stored run, including its
// point-in-time level plan, matching the HTTP symbols route.
func (p *Postgres) ScoringSymbol(ctx context.Context, market, id, symbol string) (autotrader.ScoringRun, error) {
	var run autotrader.ScoringRun
	if !autotrader.ValidMarket(market) || !autotrader.ValidSymbol(symbol) {
		return run, scoringValidationError()
	}
	if !autotrader.ValidRunID(id) {
		return run, scoringValidationError()
	}
	err := p.readAT(ctx, func(ctx context.Context, tx pgx.Tx) error {
		loaded, err := p.scoringRunDetail(ctx, tx, market, id, symbol)
		if err != nil {
			return err
		}
		run = loaded
		return nil
	})
	if err != nil {
		return autotrader.ScoringRun{}, scoringReadError(ctx, err)
	}
	return run, nil
}

func (p *Postgres) scoringRunDetail(ctx context.Context, tx pgx.Tx, market, id, symbol string) (autotrader.ScoringRun, error) {
	var summary autotrader.ScoringRunSummary
	var payloadRaw []byte
	err := tx.QueryRow(ctx, `
		SELECT id::text, market, venue, session, cutoff_at, stored_at, payload
		  FROM review.candidate_scoring_runs
		 WHERE id = $1::uuid`, id).Scan(
		&summary.ID, &summary.Market, &summary.Venue, &summary.Session,
		&summary.CutoffAt, &summary.StoredAt, &payloadRaw)
	if err == pgx.ErrNoRows {
		return autotrader.ScoringRun{}, scoringNotFoundError()
	}
	if err != nil {
		return autotrader.ScoringRun{}, err
	}
	if summary.Market != market {
		return autotrader.ScoringRun{}, scoringNotFoundForMarketError()
	}
	payload, err := decodeJSONObject(payloadRaw)
	if err != nil {
		return autotrader.ScoringRun{}, autotrader.ScoringSchemaMismatch()
	}
	summary, err = scoringSummaryFromPayload(summary, payload)
	if err != nil {
		return autotrader.ScoringRun{}, err
	}
	selected, symbolSet, err := selectScoringBoards(payload, symbol)
	if err != nil {
		return autotrader.ScoringRun{}, err
	}

	names, err := p.scoringNames(ctx, tx, summary.Market, symbolSet)
	if err != nil {
		return autotrader.ScoringRun{}, err
	}
	validation, err := scoringFactorValidations(payload)
	if err != nil {
		return autotrader.ScoringRun{}, err
	}

	planMarket, unavailable, err := p.planContextForRun(ctx, tx, summary)
	if err != nil {
		return autotrader.ScoringRun{}, err
	}
	var plansBySymbol map[string][]autotrader.DerivedLevelPlan
	if planMarket != "" {
		symbols := make([]string, 0, len(symbolSet))
		for s := range symbolSet {
			symbols = append(symbols, s)
		}
		sort.Strings(symbols)
		plans, err := p.readDerivedForRun(ctx, tx, planMarket, summary.ID, symbols)
		if err != nil {
			return autotrader.ScoringRun{}, err
		}
		plansBySymbol = make(map[string][]autotrader.DerivedLevelPlan, len(plans))
		for _, plan := range plans {
			plansBySymbol[plan.Symbol] = append(plansBySymbol[plan.Symbol], plan)
		}
	}

	var levelPlan *autotrader.ScoringLevelPlan
	levelPlanReason := ""
	if symbol != "" {
		levelPlan, levelPlanReason, err = p.readPointInTimePlan(ctx, tx, summary, planMarket, unavailable, symbol)
		if err != nil {
			return autotrader.ScoringRun{}, err
		}
	}
	return assembleScoringRun(summary, payload, market, id, symbol, selected, names, validation,
		plansBySymbol, unavailable, levelPlan, levelPlanReason)
}

func selectScoringBoards(payload map[string]json.RawMessage, symbol string) (map[string][]json.RawMessage, map[string]bool, error) {
	selected := make(map[string][]json.RawMessage, len(scoringBoards))
	symbolSet := map[string]bool{}
	anyRow := false
	for _, board := range scoringBoards {
		raw, ok := payload[board]
		if !ok || isJSONNull(raw) {
			selected[board] = nil
			continue
		}
		var rows []json.RawMessage
		if err := json.Unmarshal(raw, &rows); err != nil {
			return nil, nil, autotrader.ScoringSchemaMismatch()
		}
		filtered := make([]json.RawMessage, 0, len(rows))
		for _, rawRow := range rows {
			rowObj, err := decodeJSONObject(rawRow)
			if err != nil {
				return nil, nil, autotrader.ScoringSchemaMismatch()
			}
			rowSymbol, err := requiredString(rowObj, "symbol")
			if err != nil {
				return nil, nil, err
			}
			if symbol != "" && rowSymbol != symbol {
				continue
			}
			filtered = append(filtered, rawRow)
			symbolSet[rowSymbol] = true
			anyRow = true
		}
		selected[board] = filtered
	}
	if symbol != "" && !anyRow {
		return nil, nil, scoringNotFoundError()
	}
	return selected, symbolSet, nil
}

func assembleScoringRun(summary autotrader.ScoringRunSummary, payload map[string]json.RawMessage, market, id, symbol string, selected map[string][]json.RawMessage, names map[string]string, validation map[string]scoringFactorValidation, plansBySymbol map[string][]autotrader.DerivedLevelPlan, unavailable string, levelPlan *autotrader.ScoringLevelPlan, levelPlanReason string) (autotrader.ScoringRun, error) {
	boards := make(map[string][]autotrader.ScoringRow, len(scoringBoards))
	for _, board := range scoringBoards {
		rawRows, present := selected[board]
		if !present || rawRows == nil {
			boards[board] = nil
			continue
		}
		rows := make([]autotrader.ScoringRow, 0, len(rawRows))
		for _, rawRow := range rawRows {
			rowObj, err := decodeJSONObject(rawRow)
			if err != nil {
				return autotrader.ScoringRun{}, autotrader.ScoringSchemaMismatch()
			}
			rowSymbol, _ := requiredString(rowObj, "symbol")
			rowKind := scanRowKind(rowObj)
			derived, reason := selectDerivedPlan(board, rowSymbol, rowKind, plansBySymbol, unavailable)
			row, err := projectScoringRow(board, rowObj, names[rowSymbol], validation, derived, reason)
			if err != nil {
				return autotrader.ScoringRun{}, err
			}
			rows = append(rows, row)
		}
		boards[board] = rows
	}

	var states map[string]autotrader.ScoringBoardState
	if rawStates, ok := payload["board_states"]; ok && !isJSONNull(rawStates) {
		if err := json.Unmarshal(rawStates, &states); err != nil {
			return autotrader.ScoringRun{}, autotrader.ScoringSchemaMismatch()
		}
		if len(states) == 0 {
			states = nil
		}
	}

	// The HTTP v1 run response omits this stored evidence. The board's DB
	// reader exposes it alongside the row-level validation state.
	var factorValidation map[string]autotrader.FactorValidation
	if raw, present := payload["factor_validation"]; present {
		if err := json.Unmarshal(raw, &factorValidation); err != nil {
			return autotrader.ScoringRun{}, autotrader.ScoringSchemaMismatch()
		}
	}

	policyVersion, _ := optionalStringRaw(payload, "policy_version")
	run := autotrader.ScoringRun{
		ScoringRunSummary: summary,
		Boards:            boards,
		FactorValidation:  factorValidation,
		States:            states,
		PolicyVersion:     derefString(policyVersion),
		Symbol:            symbol,
	}
	if symbol != "" {
		run.Name = firstRowName(boards)
		run.LevelPlan = levelPlan
		run.LevelPlanReason = levelPlanReason
	}
	if validated, err := autotrader.ValidateScoringRunView(run, market, id); err != nil {
		return autotrader.ScoringRun{}, err
	} else {
		run = validated
	}
	return run, nil
}

func scoringNotFoundForMarketError() error {
	return &autotrader.CallError{Code: autotrader.ErrorCodeFeatureOff, Status: 404}
}

func scoringSummaryFromPayload(summary autotrader.ScoringRunSummary, payload map[string]json.RawMessage) (autotrader.ScoringRunSummary, error) {
	basis, err := optionalStringRaw(payload, "price_basis_at")
	if err != nil {
		return summary, err
	}
	present := basis != nil && *basis != ""
	if present {
		parsed, err := time.Parse(time.RFC3339Nano, *basis)
		if err != nil {
			return summary, autotrader.ScoringSchemaMismatch()
		}
		summary.PriceBasisAt = &parsed
	}
	reason, err := optionalStringRaw(payload, "price_basis_reason")
	if err != nil {
		return summary, err
	}
	if reason != nil && *reason != "" {
		summary.PriceBasisReason = *reason
	} else if !present {
		summary.PriceBasisReason = "not_recorded"
	}
	if !autotrader.ValidScoringRunSummaryForMarket(summary, summary.Market) {
		return summary, autotrader.ScoringSchemaMismatch()
	}
	return summary, nil
}

func firstRowName(boards map[string][]autotrader.ScoringRow) string {
	for _, board := range scoringBoards {
		rows := boards[board]
		if len(rows) > 0 {
			return rows[0].Name
		}
	}
	return ""
}

func scanRowKind(row map[string]json.RawMessage) string {
	raw, ok := row["row_kind"]
	if !ok || isJSONNull(raw) {
		return ""
	}
	var kind string
	if json.Unmarshal(raw, &kind) != nil {
		return ""
	}
	return kind
}

func selectDerivedPlan(board, symbol, rowKind string, plans map[string][]autotrader.DerivedLevelPlan, unavailable string) (*autotrader.DerivedLevelPlan, string) {
	if unavailable != "" {
		return nil, unavailable
	}
	side := scoringBoardSide[board]
	if side == "" {
		return nil, "not_applicable_board"
	}
	var candidates []autotrader.DerivedLevelPlan
	for _, plan := range plans[symbol] {
		if plan.Side != nil && *plan.Side == side {
			candidates = append(candidates, plan)
		}
	}
	if len(candidates) == 0 {
		if side == "reduce" {
			return nil, "no_reduce_plan"
		}
		return nil, "no_plan_for_run"
	}
	for i := range candidates {
		if planBelongsToRow(candidates[i], board, rowKind) {
			plan := candidates[i]
			return &plan, ""
		}
	}
	return nil, "no_plan_for_row"
}

func planBelongsToRow(plan autotrader.DerivedLevelPlan, board, rowKind string) bool {
	if plan.ScoringBoard != nil && *plan.ScoringBoard != board {
		return false
	}
	if rowKind == "" {
		return true
	}
	planKind := "new_entry"
	if plan.ScoringRowKind != nil && *plan.ScoringRowKind != "" {
		planKind = *plan.ScoringRowKind
	}
	return planKind == rowKind
}

// scoringNames reads the current symbol master names for the granted universe
// tables. Binance instruments grant only id, venue and venue_symbol; the
// scoring universe is USDT-quoted USD-M, so the base asset is the venue symbol
// without its USDT suffix.
func (p *Postgres) scoringNames(ctx context.Context, tx pgx.Tx, market string, symbols map[string]bool) (map[string]string, error) {
	names := map[string]string{}
	if len(symbols) == 0 {
		return names, nil
	}
	list := make([]string, 0, len(symbols))
	for symbol := range symbols {
		list = append(list, symbol)
	}
	sort.Strings(list)
	trim := func(value *string) string {
		if value == nil {
			return ""
		}
		return strings.TrimSpace(*value)
	}
	switch market {
	case "kr":
		rows, err := tx.Query(ctx, `SELECT symbol, name FROM public.kr_symbol_universe WHERE symbol = ANY($1::text[])`, list)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var symbol string
			var name *string
			if err := rows.Scan(&symbol, &name); err != nil {
				return nil, err
			}
			if cleaned := trim(name); cleaned != "" {
				names[symbol] = cleaned
			}
		}
		return names, rows.Err()
	case "us":
		rows, err := tx.Query(ctx, `SELECT symbol, COALESCE(NULLIF(btrim(name_en), ''), name_kr) AS name FROM public.us_symbol_universe WHERE symbol = ANY($1::text[])`, list)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var symbol string
			var name *string
			if err := rows.Scan(&symbol, &name); err != nil {
				return nil, err
			}
			if cleaned := trim(name); cleaned != "" {
				names[symbol] = cleaned
			}
		}
		return names, rows.Err()
	case "upbit":
		rows, err := tx.Query(ctx, `SELECT market, korean_name FROM public.upbit_symbol_universe WHERE market = ANY($1::text[])`, list)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var symbol string
			var name *string
			if err := rows.Scan(&symbol, &name); err != nil {
				return nil, err
			}
			if cleaned := trim(name); cleaned != "" {
				names[symbol] = cleaned
			}
		}
		return names, rows.Err()
	case "binance":
		rows, err := tx.Query(ctx, `SELECT DISTINCT venue_symbol FROM public.crypto_instruments WHERE venue = 'binance' AND venue_symbol = ANY($1::text[])`, list)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var symbol string
			if err := rows.Scan(&symbol); err != nil {
				return nil, err
			}
			if name := strings.TrimSuffix(symbol, "USDT"); name != "" && name != symbol {
				names[symbol] = strings.TrimSpace(name)
			}
		}
		return names, rows.Err()
	}
	return names, nil
}

func scoringFactorValidations(payload map[string]json.RawMessage) (map[string]scoringFactorValidation, error) {
	raw, ok := payload["factor_validation"]
	if !ok || isJSONNull(raw) {
		return map[string]scoringFactorValidation{}, nil
	}
	var validation map[string]scoringFactorValidation
	if err := json.Unmarshal(raw, &validation); err != nil {
		return nil, autotrader.ScoringSchemaMismatch()
	}
	if validation == nil {
		validation = map[string]scoringFactorValidation{}
	}
	return validation, nil
}

func (p *Postgres) planContextForRun(ctx context.Context, tx pgx.Tx, run autotrader.ScoringRunSummary) (string, string, error) {
	if run.Market == "binance" {
		return "", "plan_product_unsupported", nil
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.level_plans') IS NOT NULL AND to_regclass('public.level_plan_batches') IS NOT NULL`).Scan(&exists); err != nil {
		return "", "", err
	}
	if !exists {
		return "", "source_unavailable", nil
	}
	planMarket := run.Market
	if run.Venue == "NXT" {
		planMarket = "kr_nxt"
	}
	return planMarket, "", nil
}

func projectScoringRow(board string, stored map[string]json.RawMessage, name string, validation map[string]scoringFactorValidation, derived *autotrader.DerivedLevelPlan, derivedReason string) (autotrader.ScoringRow, error) {
	var row autotrader.ScoringRow
	projected := make(map[string]json.RawMessage, len(stored)+8)
	for key, raw := range stored {
		projected[key] = raw
	}
	if _, err := requiredString(stored, "symbol"); err != nil {
		return row, err
	}
	rawFactors, ok := stored["factors"]
	if !ok || isJSONNull(rawFactors) {
		return row, autotrader.ScoringSchemaMismatch()
	}
	var factorObjects map[string]json.RawMessage
	if err := json.Unmarshal(rawFactors, &factorObjects); err != nil || factorObjects == nil {
		return row, autotrader.ScoringSchemaMismatch()
	}

	rawName, _ := json.Marshal(name)
	projected["name"] = rawName

	scoreKey := scoringScoreKeyForBoard[board]
	rawScore, scorePresent := stored[scoreKey]
	var scoreValue *string
	if scorePresent && !isJSONNull(rawScore) {
		var text string
		if err := json.Unmarshal(rawScore, &text); err != nil {
			return row, autotrader.ScoringSchemaMismatch()
		}
		text = exactScore(text)
		scoreValue = &text
		encoded, _ := json.Marshal(text)
		projected[scoreKey] = encoded
	}
	rawReason, reasonPresent := stored["score_unavailable_reason"]
	var storedScoreReason *string
	if reasonPresent && !isJSONNull(rawReason) {
		var text string
		if err := json.Unmarshal(rawReason, &text); err != nil {
			return row, autotrader.ScoringSchemaMismatch()
		}
		storedScoreReason = &text
	}
	scoreReason := storedScoreReason
	if scoreValue == nil && scoreReason == nil {
		defaultReason := "not_recorded"
		scoreReason = &defaultReason
	}
	if scoreReason != nil {
		projected["score_unavailable_reason"], _ = json.Marshal(*scoreReason)
	} else {
		projected["score_unavailable_reason"] = json.RawMessage("null")
	}

	if raw, present := stored["data_readiness"]; present && !isJSONNull(raw) {
		text, err := decodeStoredReadiness(raw)
		if err != nil {
			return row, autotrader.ScoringSchemaMismatch()
		}
		projected["data_readiness"], _ = json.Marshal(text)
		projected["data_readiness_unknown_reason"] = json.RawMessage("null")
	} else {
		projected["data_readiness"] = json.RawMessage("null")
		projected["data_readiness_unknown_reason"], _ = json.Marshal("not_recorded")
	}

	if board == "sell" || board == "futures_close" {
		reduceReason := scoreReason
		if raw, present := stored["reduce_basis_unknown_reason"]; present && !isJSONNull(raw) {
			var text string
			if err := json.Unmarshal(raw, &text); err != nil {
				return row, autotrader.ScoringSchemaMismatch()
			}
			if text != "" {
				reduceReason = &text
			}
		}
		if reduceReason != nil {
			projected["reduce_basis_unknown_reason"], _ = json.Marshal(*reduceReason)
		} else {
			projected["reduce_basis_unknown_reason"] = json.RawMessage("null")
		}
	} else {
		projected["reduce_basis_unknown_reason"] = json.RawMessage("null")
	}

	projectedFactors := make(map[string]json.RawMessage, len(factorObjects))
	for name, rawFactor := range factorObjects {
		var factor map[string]json.RawMessage
		if err := json.Unmarshal(rawFactor, &factor); err != nil || factor == nil {
			return row, autotrader.ScoringSchemaMismatch()
		}
		if rawPercentile, present := factor["percentile"]; present && !isJSONNull(rawPercentile) {
			var text string
			if err := json.Unmarshal(rawPercentile, &text); err != nil {
				return row, autotrader.ScoringSchemaMismatch()
			}
			encoded, _ := json.Marshal(exactScore(text))
			factor["percentile"] = encoded
		}
		usageRaw, usagePresent := factor["usage"]
		if !usagePresent || isJSONNull(usageRaw) {
			factor["usage_reason"], _ = json.Marshal("not_recorded")
		} else {
			factor["usage_reason"] = json.RawMessage("null")
		}
		var state any
		if entry, ok := validation[name]; ok && entry.ValidationState != nil {
			state = *entry.ValidationState
		}
		if state == nil {
			factor["validation_state"] = json.RawMessage("null")
		} else {
			factor["validation_state"], _ = json.Marshal(state)
		}
		encoded, err := json.Marshal(factor)
		if err != nil {
			return row, autotrader.ScoringSchemaMismatch()
		}
		projectedFactors[name] = encoded
	}
	encodedFactors, err := json.Marshal(projectedFactors)
	if err != nil {
		return row, autotrader.ScoringSchemaMismatch()
	}
	projected["factors"] = encodedFactors

	if derived != nil {
		encoded, err := json.Marshal(derived)
		if err != nil {
			return row, autotrader.ScoringSchemaMismatch()
		}
		projected["derived_level_plan"] = encoded
		projected["derived_level_plan_reason"] = json.RawMessage("null")
	} else {
		projected["derived_level_plan"] = json.RawMessage("null")
		if derivedReason != "" {
			projected["derived_level_plan_reason"], _ = json.Marshal(derivedReason)
		} else {
			projected["derived_level_plan_reason"] = json.RawMessage("null")
		}
	}
	encoded, err := json.Marshal(projected)
	if err != nil {
		return row, autotrader.ScoringSchemaMismatch()
	}
	if err := json.Unmarshal(encoded, &row); err != nil {
		return autotrader.ScoringRow{}, autotrader.ScoringSchemaMismatch()
	}
	return row, nil
}

func decodeStoredReadiness(raw json.RawMessage) (string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return "", fmt.Errorf("empty readiness")
	}
	if strings.HasPrefix(trimmed, `"`) {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", err
		}
		return text, nil
	}
	if trimmed == "true" || trimmed == "false" {
		return trimmed, nil
	}
	if _, err := json.Number(trimmed).Float64(); err == nil {
		return trimmed, nil
	}
	return "", fmt.Errorf("not a number")
}

func decodeJSONObject(raw []byte) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, autotrader.ScoringSchemaMismatch()
	}
	return object, nil
}

func isJSONNull(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed == "" || trimmed == "null"
}

func requiredString(object map[string]json.RawMessage, key string) (string, error) {
	raw, ok := object[key]
	if !ok || isJSONNull(raw) {
		return "", autotrader.ScoringSchemaMismatch()
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return "", autotrader.ScoringSchemaMismatch()
	}
	return text, nil
}

func optionalStringRaw(object map[string]json.RawMessage, key string) (*string, error) {
	raw, ok := object[key]
	if !ok || isJSONNull(raw) {
		return nil, nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return nil, autotrader.ScoringSchemaMismatch()
	}
	return &text, nil
}
