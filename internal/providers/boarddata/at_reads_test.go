package boarddata

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func atFixtureJSON(t *testing.T, rel string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "at-contract", rel))
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := yaml.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func atFixtureObject(t *testing.T, rel string) map[string]any {
	t.Helper()
	encoded := atFixtureJSON(t, rel)
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		t.Fatal(err)
	}
	return object
}

func atFixtureDecode(t *testing.T, rel string, dest any) {
	t.Helper()
	if err := json.Unmarshal(atFixtureJSON(t, rel), dest); err != nil {
		t.Fatal(err)
	}
}

func normalizeJSONTimestamps(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			v[key] = normalizeJSONTimestamps(item)
		}
		return v
	case []any:
		for i, item := range v {
			v[i] = normalizeJSONTimestamps(item)
		}
		return v
	case string:
		if parsed, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return "TS:" + parsed.UTC().Format(time.RFC3339Nano)
		}
		return v
	default:
		return value
	}
}

func canonicalJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(normalizeJSONTimestamps(decoded))
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func assertCanonicalJSONEqual(t *testing.T, want, got any) {
	t.Helper()
	w, g := canonicalJSON(t, want), canonicalJSON(t, got)
	if w != g {
		t.Fatalf("view differs from recorded AT contract fixture\nwant: %s\ngot:  %s", w, g)
	}
}

func atFixtureDB(t *testing.T) (*pgx.Conn, *Postgres) {
	t.Helper()
	admin, dsn := publicMinuteFixtureDB(t)
	ctx := context.Background()
	for _, statement := range []string{
		`CREATE SCHEMA review`,
		`CREATE TABLE review.candidate_scoring_runs (
			id uuid PRIMARY KEY, market text NOT NULL, venue text NOT NULL, session text NOT NULL,
			cutoff_at timestamptz NOT NULL, stored_at timestamptz NOT NULL, payload jsonb NOT NULL)`,
		`CREATE TABLE public.kr_symbol_universe (symbol text PRIMARY KEY, name text)`,
		`CREATE TABLE public.us_symbol_universe (symbol text PRIMARY KEY, name_en text, name_kr text)`,
		`CREATE TABLE public.upbit_symbol_universe (market text PRIMARY KEY, korean_name text)`,
		`CREATE TABLE public.crypto_instruments (id bigint, venue text, venue_symbol text)`,
		`CREATE TABLE public.level_plan_batches (
			id bigint PRIMARY KEY, market text NOT NULL, observed_at timestamptz NOT NULL,
			cutoff_at timestamptz NOT NULL, session_date date NOT NULL, rules_version text NOT NULL,
			params jsonb NOT NULL, watchlist_state text NOT NULL, warnings text[] NOT NULL DEFAULT '{}',
			plan_count integer NOT NULL)`,
		`CREATE TABLE public.level_plans (
			id bigint PRIMARY KEY, batch_id bigint NOT NULL, market text NOT NULL, symbol text NOT NULL,
			plan_version integer NOT NULL, state text NOT NULL, reason_code text,
			rationale_codes text[] NOT NULL, quote_currency text NOT NULL, buy_limit_price numeric,
			buy_max_price numeric, quantity numeric, notional numeric, sell_target_price numeric,
			stop_price numeric, invalidation_price numeric, valid_until timestamptz, budget numeric NOT NULL,
			budget_source text NOT NULL, data_cutoff timestamptz NOT NULL, last_bar_at timestamptz,
			mock_only boolean NOT NULL, atr numeric, support_price numeric, resistance_price numeric,
			reason_detail text, input_sha256 text NOT NULL, inputs jsonb NOT NULL DEFAULT '{}'::jsonb,
			scoring_run_id uuid, session text, venue text, account_type text, side text, rule_version text,
			horizon text, trigger_kind text, trigger_params jsonb, price_method text, price_lower numeric,
			price_upper numeric, price_params jsonb, judgement text, thesis_state text,
			next_review_date date, created_at timestamptz NOT NULL DEFAULT now())`,
		`CREATE TABLE public.strategy_stage_events (
			version bigint PRIMARY KEY, strategy_id text NOT NULL, code_sha text NOT NULL,
			markets text[] NOT NULL, price_inputs text[] NOT NULL, non_price_inputs text[] NOT NULL,
			stage text NOT NULL, evidence_refs text[] NOT NULL, metrics jsonb NOT NULL,
			live_decision_ref text, recorded_at timestamptz NOT NULL)`,
	} {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	provider, err := OpenPostgres(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provider.Close)
	return admin, provider
}

func fixtureString(object map[string]any, key string) (string, bool) {
	value, ok := object[key]
	if !ok || value == nil {
		return "", false
	}
	switch v := value.(type) {
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	}
	return "", false
}

func fixtureNullable(object map[string]any, key string) any {
	value, ok := fixtureString(object, key)
	if !ok {
		return nil
	}
	return value
}

func fixtureStrings(object map[string]any, key string) []string {
	value, ok := object[key]
	if !ok || value == nil {
		return []string{}
	}
	items, _ := value.([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.(string))
	}
	return out
}

func fixtureBool(object map[string]any, key string) bool {
	value, _ := object[key].(bool)
	return value
}

func insertFixtureRun(t *testing.T, conn *pgx.Conn, object map[string]any, payload map[string]any) string {
	t.Helper()
	runID, _ := fixtureString(object, "run_id")
	venue, _ := fixtureString(object, "venue")
	session, _ := fixtureString(object, "session")
	market, _ := fixtureString(object, "market")
	cutoff, _ := fixtureString(object, "cutoff_at")
	stored, _ := fixtureString(object, "stored_at")
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(context.Background(), `
		INSERT INTO review.candidate_scoring_runs (id, market, venue, session, cutoff_at, stored_at, payload)
		VALUES ($1::text::uuid, $2, $3, $4, $5::text::timestamptz, $6::text::timestamptz, $7::text::jsonb)`,
		runID, market, venue, session, cutoff, stored, string(encoded))
	if err != nil {
		t.Fatal(err)
	}
	return runID
}

func fixtureStoredPayload(object map[string]any) map[string]any {
	payload := map[string]any{}
	for _, key := range []string{"policy_version", "price_basis_at", "price_basis", "price_basis_reason", "factor_validation", "board_states", "trigger", "add_on_comparison"} {
		if value, ok := object[key]; ok {
			payload[key] = value
		}
	}
	if boards, ok := object["boards"].(map[string]any); ok {
		for _, board := range scoringBoards {
			if rows, ok := boards[board]; ok {
				payload[board] = rows
			}
		}
	}
	return payload
}

func insertFixtureNames(t *testing.T, conn *pgx.Conn, market string, object map[string]any) {
	t.Helper()
	boards, _ := object["boards"].(map[string]any)
	for _, board := range scoringBoards {
		rows, _ := boards[board].([]any)
		for _, rawRow := range rows {
			row, _ := rawRow.(map[string]any)
			name, ok := fixtureString(row, "name")
			if !ok || strings.TrimSpace(name) == "" {
				continue
			}
			symbol, _ := fixtureString(row, "symbol")
			var err error
			switch market {
			case "kr":
				_, err = conn.Exec(context.Background(), `INSERT INTO public.kr_symbol_universe (symbol, name) VALUES ($1, $2) ON CONFLICT (symbol) DO NOTHING`, symbol, name)
			case "us":
				_, err = conn.Exec(context.Background(), `INSERT INTO public.us_symbol_universe (symbol, name_en) VALUES ($1, $2) ON CONFLICT (symbol) DO NOTHING`, symbol, name)
			case "upbit":
				_, err = conn.Exec(context.Background(), `INSERT INTO public.upbit_symbol_universe (market, korean_name) VALUES ($1, $2) ON CONFLICT (market) DO NOTHING`, symbol, name)
			case "binance":
				_, err = conn.Exec(context.Background(), `INSERT INTO public.crypto_instruments (id, venue, venue_symbol) VALUES (1, 'binance', $1)`, symbol+"USDT")
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

func fixtureDerivedPlans(object map[string]any) []map[string]any {
	var plans []map[string]any
	boards, _ := object["boards"].(map[string]any)
	for _, board := range scoringBoards {
		rows, _ := boards[board].([]any)
		for _, rawRow := range rows {
			row, _ := rawRow.(map[string]any)
			plan, ok := row["derived_level_plan"].(map[string]any)
			if ok && plan != nil {
				plans = append(plans, plan)
			}
		}
	}
	return plans
}

func fixturePlanSide(fields map[string]any, market string) (session, venue string) {
	switch market {
	case "kr":
		return "krx_regular", "KRX"
	case "kr_nxt":
		return "nxt_after", "NXT"
	case "us":
		return "us_regular", "US"
	case "us_day":
		return "us_day", "US_DAY"
	case "upbit":
		return "crypto_24h", "UPBIT"
	case "binance":
		return "crypto_24h", "BINANCE"
	}
	return "", ""
}

func insertFixtureDerivedPlans(t *testing.T, conn *pgx.Conn, object map[string]any, runID string) {
	t.Helper()
	batchInserted := map[string]bool{}
	for _, plan := range fixtureDerivedPlans(object) {
		batchID, _ := fixtureString(plan, "batch_id")
		market, _ := fixtureString(plan, "market")
		observedAt, _ := fixtureString(plan, "observed_at")
		dataCutoff, _ := fixtureString(plan, "data_cutoff")
		rulesVersion, _ := fixtureString(plan, "rules_version")
		if !batchInserted[batchID] {
			params, _ := json.Marshal(map[string]any{"scoring_run_id": runID})
			sessionDate := ""
			if len(dataCutoff) >= 10 {
				sessionDate = dataCutoff[:10]
			}
			_, err := conn.Exec(context.Background(), `
				INSERT INTO public.level_plan_batches (id, market, observed_at, cutoff_at, session_date, rules_version, params, watchlist_state, warnings, plan_count)
				VALUES ($1::text::bigint, $2, $3::text::timestamptz, $4::text::timestamptz, $5::text::date, $6, $7::text::jsonb, 'present', $8, 1)`,
				batchID, market, observedAt, dataCutoff, sessionDate, rulesVersion, string(params), []string{})
			if err != nil {
				t.Fatal(err)
			}
			batchInserted[batchID] = true
		}
		side, hasSide := fixtureString(plan, "side")
		session, venue := fixturePlanSide(plan, market)
		var sessionArg, venueArg, ruleVersionArg any
		if hasSide {
			sessionArg, venueArg, ruleVersionArg = session, venue, planV2RuleVersion
		}
		triggerKind, triggerParams := any(nil), ""
		if trigger, ok := plan["trigger"].(map[string]any); ok && trigger != nil {
			triggerKind = trigger["kind"]
			params, _ := json.Marshal(trigger["params"])
			triggerParams = string(params)
		}
		priceMethod, priceLower, priceUpper, priceParams := any(nil), any(nil), any(nil), ""
		if orderPrice, ok := plan["order_price"].(map[string]any); ok && orderPrice != nil {
			priceMethod = orderPrice["method"]
			priceLower, _ = fixtureString(orderPrice, "lower_bound")
			priceUpper, _ = fixtureString(orderPrice, "upper_bound")
			params, _ := json.Marshal(orderPrice["params"])
			priceParams = string(params)
		}
		judgement, thesisState, nextReview := any(nil), any(nil), any(nil)
		if longHorizon, ok := plan["long_horizon"].(map[string]any); ok && longHorizon != nil {
			if judgement, ok = fixtureString(longHorizon, "judgement"); !ok {
				judgement = nil
			}
			thesisState, _ = fixtureString(longHorizon, "thesis_state")
			nextReview, _ = fixtureString(longHorizon, "next_review_date")
		}
		inputs := map[string]any{}
		if value, ok := fixtureString(plan, "scoring_run_id"); ok {
			inputs["scoring_run_id"] = value
		}
		if value, ok := plan["scoring_board"]; ok && value != nil {
			inputs["scoring_board"] = value
		}
		rowKind, hasKind := fixtureString(plan, "scoring_row_kind")
		if !hasKind {
			rowKind, hasKind = fixtureString(plan, "row_kind")
		}
		if hasKind {
			inputs["scoring_row_kind"] = rowKind
		}
		if value, ok := plan["held"]; ok && value != nil {
			inputs["held"] = value
		}
		inputsRaw, _ := json.Marshal(inputs)
		reasonCode := fixtureNullable(plan, "reason_code")
		accountType := fixtureNullable(plan, "account_type")
		horizon := fixtureNullable(plan, "horizon")
		var sideArg any
		if hasSide {
			sideArg = side
		}
		scoringRunArg := any(nil)
		if value, ok := fixtureString(plan, "scoring_run_id"); ok {
			scoringRunArg = value
		}
		_, err := conn.Exec(context.Background(), `
			INSERT INTO public.level_plans (
				id, batch_id, market, symbol, plan_version, state, reason_code, rationale_codes,
				quote_currency, buy_limit_price, buy_max_price, quantity, notional, sell_target_price,
				stop_price, invalidation_price, valid_until, budget, budget_source, data_cutoff,
				last_bar_at, mock_only, atr, support_price, resistance_price, reason_detail,
				input_sha256, inputs, scoring_run_id, session, venue, account_type, side,
				rule_version, horizon, trigger_kind, trigger_params, price_method, price_lower,
				price_upper, price_params, judgement, thesis_state, next_review_date)
			VALUES (
				$1::text::bigint, $2::text::bigint, $3, $4, $5::text::integer, $6, $7::text, $8,
				$9, $10::text::numeric, $11::text::numeric, $12::text::numeric, $13::text::numeric,
				$14::text::numeric, $15::text::numeric, $16::text::numeric, $17::text::timestamptz,
				$18::text::numeric, $19, $20::text::timestamptz, $21::text::timestamptz, $22::boolean,
				$23::text::numeric, $24::text::numeric, $25::text::numeric, $26::text, $27, $28::text::jsonb,
				$29::text::uuid, $30, $31, $32, $33, $34, $35, $36, NULLIF($37, '')::jsonb,
				$38, $39::text::numeric, $40::text::numeric, NULLIF($41, '')::jsonb, $42, $43,
				$44::text::date)`,
			fixtureNullable(plan, "plan_id"), batchID, market, fixtureNullable(plan, "symbol"),
			fixtureNullable(plan, "plan_version"), fixtureNullable(plan, "state"), reasonCode,
			fixtureStrings(plan, "rationale_codes"), fixtureNullable(plan, "quote_currency"),
			fixtureNullable(plan, "buy_limit_price"), fixtureNullable(plan, "buy_max_price"),
			fixtureNullable(plan, "quantity"), fixtureNullable(plan, "notional"),
			fixtureNullable(plan, "sell_target_price"), fixtureNullable(plan, "stop_price"),
			fixtureNullable(plan, "invalidation_price"), fixtureNullable(plan, "valid_until"),
			fixtureNullable(plan, "budget"), fixtureNullable(plan, "budget_source"),
			fixtureNullable(plan, "data_cutoff"), fixtureNullable(plan, "last_bar_at"),
			fixtureBool(plan, "mock_only"), fixtureNullable(plan, "atr"),
			fixtureNullable(plan, "support_price"), fixtureNullable(plan, "resistance_price"),
			fixtureNullable(plan, "reason_detail"), fixtureNullable(plan, "input_sha256"),
			string(inputsRaw), scoringRunArg, sessionArg, venueArg, accountType, sideArg,
			ruleVersionArg, horizon, triggerKind, triggerParams, priceMethod, priceLower,
			priceUpper, priceParams, judgement, thesisState, nextReview,
		)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestATDirectScoringRunListMatchesContractFixturePostgres(t *testing.T) {
	admin, provider := atFixtureDB(t)
	ctx := context.Background()
	pageFixture := atFixtureObject(t, "candidate-scoring-v1/run_page.yaml")
	runs, _ := pageFixture["runs"].([]any)
	runObj, _ := runs[0].(map[string]any)
	payload := map[string]any{}
	for _, key := range []string{"policy_version", "price_basis_at", "price_basis", "price_basis_reason"} {
		if value, ok := runObj[key]; ok {
			payload[key] = value
		}
	}
	insertFixtureRun(t, admin, runObj, payload)

	var want struct {
		Runs []autotrader.ScoringRunSummary `json:"runs"`
	}
	atFixtureDecode(t, "candidate-scoring-v1/run_page.yaml", &want)
	got, err := provider.ScoringRuns(ctx, "kr")
	if err != nil {
		t.Fatal(err)
	}
	assertCanonicalJSONEqual(t, want.Runs, got)
	latest, err := provider.ScoringLatestRun(ctx, "kr")
	if err != nil {
		t.Fatal(err)
	}
	assertCanonicalJSONEqual(t, want.Runs[:1], latest)
}

const scoringBoardKindsFixture = "candidate-scoring-v1/run_derived_board_kinds.yaml"

// The pinned response calls the attached plan's discriminator row_kind.
// The current HTTP response and the DB reader expose it under both names.
func addCurrentScoringRowKinds(object map[string]any) {
	for _, plan := range fixtureDerivedPlans(object) {
		plan["scoring_row_kind"] = plan["row_kind"]
	}
}

func TestATDirectScoringRunDetailMatchesContractFixturePostgres(t *testing.T) {
	for _, tc := range []struct {
		name, fixture  string
		withValidation bool
	}{
		{"board_kinds", scoringBoardKindsFixture, true},
		{"legacy", "candidate-scoring-v1/run.yaml", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			admin, provider := atFixtureDB(t)
			ctx := context.Background()
			object := atFixtureObject(t, tc.fixture)
			market, _ := fixtureString(object, "market")
			payload := fixtureStoredPayload(object)
			var wantValidation map[string]autotrader.FactorValidation
			if tc.withValidation {
				payload["factor_validation"] = json.RawMessage(`{
					"event_direction": {
						"validation_state": "provisional",
						"source": "synthetic",
						"source_state": "collecting",
						"source_reason": "pending_validation",
						"first_stored_session": "2026-12-04",
						"first_stored_session_reason": "first_observation"
					}
				}`)
				wantValidation = map[string]autotrader.FactorValidation{
					"event_direction": {
						ValidationState:          "provisional",
						Source:                   "synthetic",
						SourceState:              "collecting",
						SourceReason:             "pending_validation",
						FirstStoredSession:       stringPtr("2026-12-04"),
						FirstStoredSessionReason: "first_observation",
					},
				}
			}
			runID := insertFixtureRun(t, admin, object, payload)
			insertFixtureNames(t, admin, market, object)
			insertFixtureDerivedPlans(t, admin, object, runID)

			if tc.fixture == scoringBoardKindsFixture {
				addCurrentScoringRowKinds(object)
			}
			response, err := json.Marshal(object)
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/trading/api/candidate-scoring/runs/"+runID {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(response)
			}))
			defer server.Close()
			client, err := autotrader.NewScoring(server.URL, "synthetic")
			if err != nil {
				t.Fatal(err)
			}
			want, err := client.Run(ctx, market, runID)
			if err != nil {
				t.Fatal(err)
			}
			got, err := provider.ScoringRun(ctx, market, runID)
			if err != nil {
				t.Fatal(err)
			}
			assertCanonicalJSONEqual(t, wantValidation, got.FactorValidation)
			got.FactorValidation = nil
			assertCanonicalJSONEqual(t, want, got)
		})
	}
}

func TestATDirectScoringSymbolWithoutCommitProofPostgres(t *testing.T) {
	admin, provider := atFixtureDB(t)
	ctx := context.Background()
	var tracking string
	if err := admin.QueryRow(ctx, "SHOW track_commit_timestamp").Scan(&tracking); err != nil {
		t.Fatal(err)
	}
	if tracking != "off" {
		t.Skip("CI runs this test before enabling commit timestamp tracking")
	}

	object := atFixtureObject(t, "candidate-scoring-v1/symbol.yaml")
	runID := rawString(object, "run_id")
	insertFixtureNames(t, admin, "kr", object)
	insertFixtureDerivedPlans(t, admin, object, runID)

	// The plan's insert has already committed. A cutoff after that insert
	// makes all remaining as-of predicates eligible, even without proof.
	var cutoff time.Time
	if err := admin.QueryRow(ctx, "SELECT clock_timestamp() + interval '1 second'").Scan(&cutoff); err != nil {
		t.Fatal(err)
	}
	object["cutoff_at"] = cutoff.UTC().Format(time.RFC3339Nano)
	object["stored_at"] = cutoff.UTC().Add(time.Second).Format(time.RFC3339Nano)
	insertFixtureRun(t, admin, object, fixtureStoredPayload(object))

	got, err := provider.ScoringSymbol(ctx, "kr", runID, "123456")
	if err != nil {
		t.Fatal(err)
	}
	if got.LevelPlan != nil || got.LevelPlanReason != "no_plan_proven_at_cutoff" {
		t.Fatalf("unproven plan: got plan=%+v reason=%q", got.LevelPlan, got.LevelPlanReason)
	}
}

func TestATDirectScoringSymbolDetailMatchesContractFixturePostgres(t *testing.T) {
	admin, provider := atFixtureDB(t)
	ctx := context.Background()
	const fixture = "candidate-scoring-v1/symbol.yaml"
	object := atFixtureObject(t, fixture)
	market, _ := fixtureString(object, "market")
	runID := insertFixtureRun(t, admin, object, fixtureStoredPayload(object))
	insertFixtureNames(t, admin, market, object)
	insertFixtureDerivedPlans(t, admin, object, runID)

	var want autotrader.ScoringRun
	atFixtureDecode(t, fixture, &want)
	want.LevelPlan = nil
	want.LevelPlanReason = "no_plan_proven_at_cutoff"
	got, err := provider.ScoringSymbol(ctx, market, runID, "123456")
	if err != nil {
		t.Fatal(err)
	}
	assertCanonicalJSONEqual(t, want, got)

	var tracking string
	if err := admin.QueryRow(ctx, "SHOW track_commit_timestamp").Scan(&tracking); err != nil {
		t.Fatal(err)
	}
	if tracking == "off" {
		t.Log("commit timestamp tracking is off; checked the no-plan response")
		return
	}

	// The recorded cutoff predates the insert. Advance it past the actual
	// committed transaction while keeping the same plan and stored payload.
	var committedAt *time.Time
	err = admin.QueryRow(ctx, `
		SELECT pg_xact_commit_timestamp(xmin) FROM public.level_plans WHERE id = 90001
	`).Scan(&committedAt)
	if err != nil {
		t.Fatal(err)
	}
	if committedAt == nil || !committedAt.After(want.CutoffAt) {
		t.Fatalf("expected plan commit proof after the fixture cutoff, got %v", committedAt)
	}
	want.CutoffAt = committedAt.UTC().Add(time.Second)
	want.StoredAt = want.CutoffAt.Add(time.Second)
	_, err = admin.Exec(ctx, `
		UPDATE review.candidate_scoring_runs SET cutoff_at = $2, stored_at = $3 WHERE id = $1::text::uuid
	`, runID, want.CutoffAt, want.StoredAt)
	if err != nil {
		t.Fatal(err)
	}

	want.LevelPlan = &autotrader.ScoringLevelPlan{
		State:          "watch",
		MockOnly:       true,
		ReasonCode:     "missing_bars",
		RationaleCodes: []string{},
		QuoteCurrency:  "KRW",
	}
	want.LevelPlanReason = ""
	got, err = provider.ScoringSymbol(ctx, market, runID, "123456")
	if err != nil {
		t.Fatal(err)
	}
	assertCanonicalJSONEqual(t, want, got)

	// With tracking enabled, a transaction can see its own uncommitted
	// version of an otherwise eligible row, but that xmin has no timestamp.
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "UPDATE public.level_plans SET created_at = created_at WHERE id = 90001"); err != nil {
		t.Fatal(err)
	}
	var unprovenAt *time.Time
	err = tx.QueryRow(ctx, `
		SELECT pg_xact_commit_timestamp(xmin) FROM public.level_plans WHERE id = 90001
	`).Scan(&unprovenAt)
	if err != nil {
		t.Fatal(err)
	}
	if unprovenAt != nil {
		t.Fatalf("expected an xmin with no commit timestamp, got %v", unprovenAt)
	}
	plan, reason, err := provider.readPointInTimePlan(ctx, tx, want.ScoringRunSummary, market, "", "123456")
	if err != nil {
		t.Fatal(err)
	}
	if plan != nil || reason != "no_plan_proven_at_cutoff" {
		t.Fatalf("unproven xmin: got plan=%+v reason=%q", plan, reason)
	}
}

func rawString(object map[string]any, key string) string {
	value, _ := fixtureString(object, key)
	return value
}

func rawNullableString(object map[string]any, key string) *string {
	value, ok := fixtureString(object, key)
	if !ok {
		return nil
	}
	return &value
}

func nullableValue(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func insertLevelPlanResponseFixture(t *testing.T, conn *pgx.Conn, object map[string]any) {
	t.Helper()
	batchID, _ := fixtureString(object, "batch_id")
	market, _ := fixtureString(object, "market")
	generated, _ := fixtureString(object, "generated_at")
	cutoff, _ := fixtureString(object, "cutoff_at")
	sessionDate, _ := fixtureString(object, "session_date")
	rulesVersion, _ := fixtureString(object, "rules_version")
	params, _ := json.Marshal(object["params"])
	warnings := fixtureStrings(object, "warnings")
	_, err := conn.Exec(context.Background(), `
		INSERT INTO public.level_plan_batches (id, market, observed_at, cutoff_at, session_date, rules_version, params, watchlist_state, warnings, plan_count)
		VALUES ($1::text::bigint, $2, $3::text::timestamptz, $4::text::timestamptz, $5::text::date, $6, $7::text::jsonb, $8, $9, $10::text::integer)`,
		batchID, market, generated, cutoff, sessionDate, rulesVersion, string(params),
		rawString(object, "watchlist_state"), warnings, rawString(object, "plan_count"))
	if err != nil {
		t.Fatal(err)
	}
	rawPlans, _ := object["plans"].([]any)
	for _, rawPlan := range rawPlans {
		plan, _ := rawPlan.(map[string]any)
		derived := rawString(plan, "v2_source") == "derived"
		var sessionArg, venueArg, accountArg, sideArg, ruleArg, horizonArg any
		var triggerKind, priceMethod, judgement, thesis any
		var triggerParams, priceParams, priceLower, priceUpper, nextReview, validUntil any
		if !derived {
			sessionArg = nullableValue(rawNullableString(plan, "session"))
			venueArg = nullableValue(rawNullableString(plan, "venue"))
			accountArg = nullableValue(rawNullableString(plan, "account_type"))
			sideArg = nullableValue(rawNullableString(plan, "side"))
			ruleArg = nullableValue(rawNullableString(plan, "rule_version"))
			horizonArg = nullableValue(rawNullableString(plan, "horizon"))
			if trigger, ok := plan["trigger"].(map[string]any); ok && trigger != nil {
				triggerKind = trigger["kind"]
				params, _ := json.Marshal(trigger["params"])
				triggerParams = string(params)
			}
			if orderPrice, ok := plan["order_price"].(map[string]any); ok && orderPrice != nil {
				priceMethod = orderPrice["method"]
				priceLower = nullableValue(rawNullableString(orderPrice, "lower_bound"))
				priceUpper = nullableValue(rawNullableString(orderPrice, "upper_bound"))
				if orderPrice["params"] != nil {
					params, _ := json.Marshal(orderPrice["params"])
					priceParams = string(params)
				}
			}
			if longHorizon, ok := plan["long_horizon"].(map[string]any); ok && longHorizon != nil {
				judgement = fixtureNullable(longHorizon, "judgement")
				thesis = fixtureNullable(longHorizon, "thesis_state")
				nextReview = fixtureNullable(longHorizon, "next_review_date")
			}
			validUntil = nullableValue(rawNullableString(plan, "expiry"))
		}
		inputs := map[string]any{}
		if value := fixtureNullable(plan, "scoring_run_id"); value != nil {
			inputs["scoring_run_id"] = value
		}
		if value := fixtureNullable(plan, "scoring_board"); value != nil {
			inputs["scoring_board"] = value
		}
		if value := fixtureNullable(plan, "scoring_rank"); value != nil {
			inputs["scoring_rank"] = value
		}
		if value := fixtureNullable(plan, "scoring_score"); value != nil {
			inputs["scoring_score"] = value
		}
		if value := fixtureNullable(plan, "held"); value != nil {
			inputs["held"] = value
		}
		inputsRaw, _ := json.Marshal(inputs)
		_, err := conn.Exec(context.Background(), `
			INSERT INTO public.level_plans (
				id, batch_id, market, symbol, plan_version, state, reason_code, rationale_codes,
				quote_currency, buy_limit_price, buy_max_price, quantity, notional, sell_target_price,
				stop_price, invalidation_price, valid_until, budget, budget_source, data_cutoff,
				last_bar_at, mock_only, atr, support_price, resistance_price, reason_detail,
				input_sha256, inputs, scoring_run_id, session, venue, account_type, side,
				rule_version, horizon, trigger_kind, trigger_params, price_method, price_lower,
				price_upper, price_params, judgement, thesis_state, next_review_date)
			VALUES (
				$1::text::bigint, $2::text::bigint, $3, $4, $5::text::integer, $6, $7::text, $8,
				$9, NULL, NULL, $10::text::numeric, $11::text::numeric, $12::text::numeric,
				$13::text::numeric, $14::text::numeric, $15::text::timestamptz, $16::text::numeric,
				$17, $18::text::timestamptz, $19::text::timestamptz, $20::boolean, $21::text::numeric,
				$22::text::numeric, $23::text::numeric, $24::text, $25, $26::text::jsonb,
				$27::text::uuid, $28, $29, $30, $31, $32, $33, $34, NULLIF($35, '')::jsonb,
				$36, $37::text::numeric, $38::text::numeric, NULLIF($39, '')::jsonb, $40, $41,
				$42::text::date)`,
			fixtureNullable(plan, "plan_id"), batchID, market, fixtureNullable(plan, "symbol"),
			fixtureNullable(plan, "plan_version"), fixtureNullable(plan, "state"),
			fixtureNullable(plan, "reason_code"), fixtureStrings(plan, "rationale_codes"),
			fixtureNullable(plan, "quote_currency"), fixtureNullable(plan, "quantity"),
			fixtureNullable(plan, "notional"), fixtureNullable(plan, "sell_target_price"),
			fixtureNullable(plan, "stop_price"), fixtureNullable(plan, "invalidation_price"),
			validUntil, fixtureNullable(plan, "budget"), fixtureNullable(plan, "budget_source"),
			fixtureNullable(plan, "data_cutoff"), fixtureNullable(plan, "last_bar_at"),
			fixtureBool(plan, "mock_only"), fixtureNullable(plan, "atr"),
			fixtureNullable(plan, "support_price"), fixtureNullable(plan, "resistance_price"),
			fixtureNullable(plan, "reason_detail"), fixtureNullable(plan, "input_sha256"),
			string(inputsRaw), fixtureNullable(plan, "scoring_run_id"), sessionArg, venueArg,
			accountArg, sideArg, ruleArg, horizonArg, triggerKind, triggerParams, priceMethod,
			priceLower, priceUpper, priceParams, judgement, thesis, nextReview,
		)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestATDirectLevelPlansV2MatchesContractFixturesPostgres(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		symbol  string
	}{
		{"level-plans-v2/active_kr.yaml", "123456"},
		{"level-plans-v2/active_kr.yaml", "654321"},
		{"level-plans-v2/reduce_short_kr.yaml", "234567"},
	} {
		t.Run(tc.fixture+"/"+tc.symbol, func(t *testing.T) {
			admin, provider := atFixtureDB(t)
			object := atFixtureObject(t, tc.fixture)
			insertLevelPlanResponseFixture(t, admin, object)
			var response struct {
				Market      string               `json:"market"`
				BatchID     int64                `json:"batch_id"`
				SessionDate string               `json:"session_date"`
				CutoffAt    string               `json:"cutoff_at"`
				Plans       []autotrader.PlanRow `json:"plans"`
			}
			encoded := atFixtureJSON(t, tc.fixture)
			if err := json.Unmarshal(encoded, &response); err != nil {
				t.Fatal(err)
			}
			wantPlans := make([]autotrader.PlanRow, 0)
			for _, plan := range response.Plans {
				if plan.Symbol == tc.symbol {
					wantPlans = append(wantPlans, plan)
				}
			}
			want := autotrader.PlanBatch{
				Market: response.Market, BatchID: response.BatchID,
				SessionDate: response.SessionDate, CutoffAt: response.CutoffAt, Plans: wantPlans,
			}
			got, err := provider.LevelPlansV2(context.Background(), response.Market, tc.symbol)
			if err != nil {
				t.Fatal(err)
			}
			assertCanonicalJSONEqual(t, want, got)
		})
	}
}

func TestATDirectStrategyListMatchesContractFixturePostgres(t *testing.T) {
	admin, provider := atFixtureDB(t)
	ctx := context.Background()
	object := atFixtureObject(t, "strategy-registry/list.yaml")
	rawStrategies, _ := object["strategies"].([]any)
	for _, rawStrategy := range rawStrategies {
		strategy, _ := rawStrategy.(map[string]any)
		history, _ := strategy["history"].([]any)
		for _, rawEvent := range history {
			event, _ := rawEvent.(map[string]any)
			metrics, _ := json.Marshal(event["metrics"])
			_, err := admin.Exec(ctx, `
				INSERT INTO public.strategy_stage_events
					(version, strategy_id, code_sha, markets, price_inputs, non_price_inputs, stage, evidence_refs, metrics, live_decision_ref, recorded_at)
				VALUES ($1::text::bigint, $2, $3, $4, $5, $6, $7, $8, $9::text::jsonb, $10::text, $11::text::timestamptz)`,
				fixtureNullable(event, "version"), fixtureNullable(strategy, "strategy_id"),
				fixtureNullable(strategy, "code_sha"), fixtureStrings(strategy, "markets"),
				fixtureStrings(event, "price_inputs"), fixtureStrings(event, "non_price_inputs"),
				fixtureNullable(event, "stage"), fixtureStrings(event, "evidence_refs"),
				string(metrics), fixtureNullable(event, "live_decision_ref"),
				fixtureNullable(event, "recorded_at"))
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	var fixtureList struct {
		Strategies []autotrader.Strategy `json:"strategies"`
	}
	atFixtureDecode(t, "strategy-registry/list.yaml", &fixtureList)
	got, err := provider.StrategyList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertCanonicalJSONEqual(t, fixtureList.Strategies, got)
}

func TestATDirectStrategyActivityReadsPlannedOrdersAndWatchReasonsPostgres(t *testing.T) {
	admin, provider := atFixtureDB(t)
	ctx := context.Background()
	object := atFixtureObject(t, "level-plans-v2/active_kr.yaml")
	insertLevelPlanResponseFixture(t, admin, object)
	strategyID := "level_plan." + planV2RuleVersion
	_, err := admin.Exec(ctx, `
		INSERT INTO public.strategy_stage_events
			(version, strategy_id, code_sha, markets, price_inputs, non_price_inputs, stage, evidence_refs, metrics, live_decision_ref, recorded_at)
		VALUES (1, $1, $2, $3, $4, $5, 'mock_running', $6, '{}'::jsonb, NULL, '2026-12-07T05:00:00Z'::timestamptz)`,
		strategyID, "0123456789abcdef0123456789abcdef01234567",
		[]string{"kr"}, []string{"close"}, []string{}, []string{"evidence/x"})
	if err != nil {
		t.Fatal(err)
	}
	activity, err := provider.StrategyActivity(ctx, strategyID)
	if err != nil {
		t.Fatal(err)
	}
	if activity.Status != "mock_running" || activity.Stage != "mock_running" {
		t.Fatalf("status/stage = %q/%q", activity.Status, activity.Stage)
	}
	if len(activity.PlannedOrders) != 1 || rawRank(activity.PlannedOrders[0]) != 0 {
		t.Fatalf("planned orders = %+v", activity.PlannedOrders)
	}
	if got := activityText(activity.PlannedOrders[0], "plan_id"); got != "90001" {
		t.Fatalf("planned plan_id = %q", got)
	}
	if got := activityText(activity.PlannedOrders[0], "price_lower"); got != "10000" {
		t.Fatalf("planned price_lower = %q", got)
	}
	if !activity.Sources["planned_orders"].Available || len(activity.Sources["planned_orders"].TruncatedMarkets) != 0 {
		t.Fatalf("planned_orders source = %+v", activity.Sources["planned_orders"])
	}
	if !activity.Sources["level_plan_watch_reasons"].Available || len(activity.WhyNotBought["level_plan_watch_reasons"]) != 1 {
		t.Fatalf("watch reasons = %+v", activity.WhyNotBought["level_plan_watch_reasons"])
	}
	if got := activityText(activity.WhyNotBought["level_plan_watch_reasons"][0], "symbol"); got != "654321" {
		t.Fatalf("watch reason symbol = %q", got)
	}
	if activity.Sources["execution_children"].Available || activity.Sources["execution_children"].Reason != "upstream_http" {
		t.Fatalf("execution_children source = %+v", activity.Sources["execution_children"])
	}
	if activity.Sources["level_plan_executor_refusals"].Reason != "not_persisted" || activity.Sources["stratrun_shadow_decisions"].Reason != "not_persisted" {
		t.Fatalf("static sources = %+v %+v", activity.Sources["level_plan_executor_refusals"], activity.Sources["stratrun_shadow_decisions"])
	}
}

func TestExactScoreAndDecimalHelpers(t *testing.T) {
	for input, want := range map[string]string{
		"0.5": "0.5", "10": "10", "1/2": "0.5", "3/4": "0.75", "5/2": "2.5",
		"-1/2": "-0.5", "1/3": "1/3", "1/8": "0.125", "1/20": "0.05", "2/4": "0.5",
	} {
		if got := exactScore(input); got != want {
			t.Errorf("exactScore(%q) = %q, want %q", input, got, want)
		}
	}
	for input, want := range map[string]string{
		"150.000000000000000000": "150", "100.100000000000": "100.1",
		"0.000000000000": "0", "12": "12", "-0.500000000000": "-0.5",
	} {
		if got := normalizeDecimal(input); got != want {
			t.Errorf("normalizeDecimal(%q) = %q, want %q", input, got, want)
		}
	}
	if got := pyTime(time.Date(2026, 12, 7, 5, 0, 0, 0, time.UTC)); got != "2026-12-07T05:00:00+00:00" {
		t.Errorf("pyTime = %q", got)
	}
}

func TestDerivedPlanSelectionByBoardAndRowKind(t *testing.T) {
	str := func(value string) *string { return &value }
	plans := map[string][]autotrader.DerivedLevelPlan{
		"123456": {
			{Symbol: "123456", PlanID: int64Ptr(2), Side: str("buy"), ScoringBoard: str("buy"), ScoringRowKind: str("add_on")},
			{Symbol: "123456", PlanID: int64Ptr(1), Side: str("buy"), ScoringBoard: str("buy"), ScoringRowKind: str("new_entry")},
			{Symbol: "123456", PlanID: int64Ptr(3), Side: str("reduce"), ScoringBoard: str("sell")},
		},
	}
	plan, reason := selectDerivedPlan("buy", "123456", "new_entry", plans, "")
	if plan == nil || *plan.PlanID != 1 || reason != "" {
		t.Fatalf("buy new_entry = %+v %q", plan, reason)
	}
	plan, reason = selectDerivedPlan("buy", "123456", "add_on", plans, "")
	if plan == nil || *plan.PlanID != 2 || reason != "" {
		t.Fatalf("buy add_on = %+v %q", plan, reason)
	}
	plan, reason = selectDerivedPlan("sell", "123456", "", plans, "")
	if plan == nil || *plan.PlanID != 3 || reason != "" {
		t.Fatalf("sell reduce = %+v %q", plan, reason)
	}
	plan, reason = selectDerivedPlan("cash_raising", "123456", "", plans, "")
	if plan != nil || reason != "not_applicable_board" {
		t.Fatalf("cash_raising = %+v %q", plan, reason)
	}
	plan, reason = selectDerivedPlan("buy", "123456", "add_on", map[string][]autotrader.DerivedLevelPlan{
		"123456": {{PlanID: int64Ptr(1), Side: str("buy"), ScoringBoard: str("buy"), ScoringRowKind: str("new_entry")}},
	}, "")
	if plan != nil || reason != "no_plan_for_row" {
		t.Fatalf("row kind mismatch = %+v %q", plan, reason)
	}
	plan, reason = selectDerivedPlan("buy", "123456", "new_entry", map[string][]autotrader.DerivedLevelPlan{}, "")
	if plan != nil || reason != "no_plan_for_run" {
		t.Fatalf("no plan buy = %+v %q", plan, reason)
	}
	plan, reason = selectDerivedPlan("sell", "123456", "", map[string][]autotrader.DerivedLevelPlan{}, "")
	if plan != nil || reason != "no_reduce_plan" {
		t.Fatalf("no reduce plan = %+v %q", plan, reason)
	}
	plan, reason = selectDerivedPlan("buy", "123456", "new_entry", plans, "plan_product_unsupported")
	if plan != nil || reason != "plan_product_unsupported" {
		t.Fatalf("unavailable = %+v %q", plan, reason)
	}
}

func fixtureInt(t *testing.T, value any) int64 {
	t.Helper()
	text := ""
	switch v := value.(type) {
	case json.Number:
		text = v.String()
	case string:
		text = v
	}
	parsed, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		t.Fatalf("fixture integer %v: %v", value, err)
	}
	return parsed
}

func fixtureTime(t *testing.T, object map[string]any, key string) time.Time {
	t.Helper()
	text, ok := fixtureString(object, key)
	if !ok {
		t.Fatalf("fixture time %s missing", key)
	}
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("fixture time %s=%q: %v", key, text, err)
	}
	return parsed
}

func fixtureTimePtr(t *testing.T, object map[string]any, key string) *time.Time {
	t.Helper()
	text, ok := fixtureString(object, key)
	if !ok {
		return nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("fixture time %s=%q: %v", key, text, err)
	}
	return &parsed
}

func fixtureLevelPlanRowFromDerived(t *testing.T, plan map[string]any) levelPlanRow {
	t.Helper()
	row := levelPlanRow{
		ID:            fixtureInt(t, plan["plan_id"]),
		BatchID:       fixtureInt(t, plan["batch_id"]),
		Market:        rawString(plan, "market"),
		Symbol:        rawString(plan, "symbol"),
		PlanVersion:   fixtureInt(t, plan["plan_version"]),
		State:         rawString(plan, "state"),
		ReasonCode:    rawNullableString(plan, "reason_code"),
		Rationale:     fixtureStrings(plan, "rationale_codes"),
		QuoteCurrency: rawString(plan, "quote_currency"),
		Quantity:      rawNullableString(plan, "quantity"),
		Notional:      rawNullableString(plan, "notional"),
		SellTarget:    rawNullableString(plan, "sell_target_price"),
		StopPrice:     rawNullableString(plan, "stop_price"),
		Invalidation:  rawNullableString(plan, "invalidation_price"),
		ValidUntil:    fixtureTimePtr(t, plan, "valid_until"),
		Budget:        rawString(plan, "budget"),
		BudgetSource:  rawString(plan, "budget_source"),
		DataCutoff:    fixtureTime(t, plan, "data_cutoff"),
		LastBarAt:     fixtureTimePtr(t, plan, "last_bar_at"),
		MockOnly:      fixtureBool(plan, "mock_only"),
		Atr:           rawNullableString(plan, "atr"),
		Support:       rawNullableString(plan, "support_price"),
		Resistance:    rawNullableString(plan, "resistance_price"),
		ReasonDetail:  rawNullableString(plan, "reason_detail"),
		InputSHA256:   rawString(plan, "input_sha256"),
		BuyLimit:      rawNullableString(plan, "buy_limit_price"),
		BuyMax:        rawNullableString(plan, "buy_max_price"),
		AccountType:   rawNullableString(plan, "account_type"),
		Side:          rawNullableString(plan, "side"),
		Horizon:       rawNullableString(plan, "horizon"),
		ScoringBoard:  rawNullableString(plan, "scoring_board"),
		RulesVersion:  rawString(plan, "rules_version"),
		ObservedAt:    fixtureTime(t, plan, "observed_at"),
		BatchCutoffAt: fixtureTime(t, plan, "data_cutoff"),
	}
	if kind := rawNullableString(plan, "scoring_row_kind"); kind != nil {
		row.ScoringKind = kind
	} else {
		row.ScoringKind = rawNullableString(plan, "row_kind")
	}
	if row.Side != nil {
		session, venue := fixturePlanSide(plan, row.Market)
		row.Session, row.Venue = &session, &venue
		ruleVersion := planV2RuleVersion
		row.RuleVersion = &ruleVersion
	}
	if trigger, ok := plan["trigger"].(map[string]any); ok && trigger != nil {
		kind, _ := fixtureString(trigger, "kind")
		row.TriggerKind = &kind
		params, _ := json.Marshal(trigger["params"])
		row.TriggerParams = string(params)
	}
	if orderPrice, ok := plan["order_price"].(map[string]any); ok && orderPrice != nil {
		method, _ := fixtureString(orderPrice, "method")
		row.PriceMethod = &method
		row.PriceLower = rawNullableString(orderPrice, "lower_bound")
		row.PriceUpper = rawNullableString(orderPrice, "upper_bound")
		if orderPrice["params"] != nil {
			params, _ := json.Marshal(orderPrice["params"])
			row.PriceParams = string(params)
		}
	}
	if longHorizon, ok := plan["long_horizon"].(map[string]any); ok && longHorizon != nil {
		row.Judgement = rawNullableString(longHorizon, "judgement")
		row.ThesisState = rawNullableString(longHorizon, "thesis_state")
		if value, ok := fixtureString(longHorizon, "next_review_date"); ok {
			parsed, err := time.Parse("2006-01-02", value)
			if err != nil {
				t.Fatal(err)
			}
			row.NextReview = &parsed
		}
	}
	if held, ok := plan["held"]; ok && held != nil {
		encoded, _ := json.Marshal(held)
		row.Held = string(encoded)
	}
	return row
}

func TestDerivedPlanV2MatchesRecordedFixtures(t *testing.T) {
	for _, fixture := range []string{
		scoringBoardKindsFixture,
		"candidate-scoring-v1/run.yaml",
		"candidate-scoring-v1/symbol.yaml",
	} {
		t.Run(fixture, func(t *testing.T) {
			object := atFixtureObject(t, fixture)
			runID := rawString(object, "run_id")
			for _, plan := range fixtureDerivedPlans(object) {
				row := fixtureLevelPlanRowFromDerived(t, plan)
				got, err := derivedPlanV2(row, row.Market, runID)
				if err != nil {
					t.Fatal(err)
				}
				var want autotrader.DerivedLevelPlan
				encoded, _ := json.Marshal(plan)
				if err := json.Unmarshal(encoded, &want); err != nil {
					t.Fatal(err)
				}
				if fixture == scoringBoardKindsFixture {
					want.ScoringRowKind = want.RowKind
				}
				assertCanonicalJSONEqual(t, want, got)
			}
		})
	}
}

func TestScoringRowProjectionMatchesRecordedFixtures(t *testing.T) {
	for _, fixture := range []string{
		"candidate-scoring-v1/run_derived_board_kinds.yaml",
		"candidate-scoring-v1/run.yaml",
		"candidate-scoring-v1/symbol.yaml",
	} {
		t.Run(fixture, func(t *testing.T) {
			object := atFixtureObject(t, fixture)
			boards, _ := object["boards"].(map[string]any)
			for _, board := range scoringBoards {
				rawRows, _ := boards[board].([]any)
				for _, rawRow := range rawRows {
					rowObj, _ := rawRow.(map[string]any)
					var want autotrader.ScoringRow
					encoded, _ := json.Marshal(rowObj)
					if err := json.Unmarshal(encoded, &want); err != nil {
						t.Fatal(err)
					}
					name := rawString(rowObj, "name")
					encodedRow, _ := json.Marshal(rowObj)
					var rawRow map[string]json.RawMessage
					if err := json.Unmarshal(encodedRow, &rawRow); err != nil {
						t.Fatal(err)
					}
					got, err := projectScoringRow(board, rawRow, name, map[string]scoringFactorValidation{}, want.DerivedLevelPlan, want.DerivedLevelPlanReason)
					if err != nil {
						t.Fatal(err)
					}
					assertCanonicalJSONEqual(t, want, got)
				}
			}
		})
	}
}

func TestLevelPlanRowV2MatchesRecordedFixtures(t *testing.T) {
	for _, fixture := range []string{
		"level-plans-v2/active_kr.yaml",
		"level-plans-v2/reduce_short_kr.yaml",
	} {
		t.Run(fixture, func(t *testing.T) {
			object := atFixtureObject(t, fixture)
			market := rawString(object, "market")
			cutoff := fixtureTime(t, object, "cutoff_at")
			rulesVersion := rawString(object, "rules_version")
			rawPlans, _ := object["plans"].([]any)
			for _, rawPlan := range rawPlans {
				planObj, _ := rawPlan.(map[string]any)
				row := fixtureLevelPlanRowFromV2(t, planObj, market, cutoff)
				var want autotrader.PlanRow
				encoded, _ := json.Marshal(planObj)
				if err := json.Unmarshal(encoded, &want); err != nil {
					t.Fatal(err)
				}
				got := planRowV2(row, market, cutoff, rulesVersion)
				assertCanonicalJSONEqual(t, want, got)
			}
		})
	}
}

func fixtureLevelPlanRowFromV2(t *testing.T, plan map[string]any, market string, cutoff time.Time) levelPlanRow {
	t.Helper()
	row := levelPlanRow{
		ID:            fixtureInt(t, plan["plan_id"]),
		BatchID:       fixtureInt(t, plan["batch_id"]),
		Market:        market,
		Symbol:        rawString(plan, "symbol"),
		PlanVersion:   fixtureInt(t, plan["plan_version"]),
		State:         rawString(plan, "state"),
		ReasonCode:    rawNullableString(plan, "reason_code"),
		Rationale:     fixtureStrings(plan, "rationale_codes"),
		QuoteCurrency: rawString(plan, "quote_currency"),
		Quantity:      rawNullableString(plan, "quantity"),
		Notional:      rawNullableString(plan, "notional"),
		SellTarget:    rawNullableString(plan, "sell_target_price"),
		StopPrice:     rawNullableString(plan, "stop_price"),
		Invalidation:  rawNullableString(plan, "invalidation_price"),
		ValidUntil:    fixtureTimePtr(t, plan, "expiry"),
		Budget:        rawString(plan, "budget"),
		BudgetSource:  rawString(plan, "budget_source"),
		DataCutoff:    fixtureTime(t, plan, "data_cutoff"),
		LastBarAt:     fixtureTimePtr(t, plan, "last_bar_at"),
		MockOnly:      fixtureBool(plan, "mock_only"),
		Atr:           rawNullableString(plan, "atr"),
		Support:       rawNullableString(plan, "support_price"),
		Resistance:    rawNullableString(plan, "resistance_price"),
		ReasonDetail:  rawNullableString(plan, "reason_detail"),
		InputSHA256:   rawString(plan, "input_sha256"),
		ScoringBoard:  rawNullableString(plan, "scoring_board"),
		ScoringKind:   rawNullableString(plan, "scoring_row_kind"),
	}
	if rawString(plan, "v2_source") != "derived" {
		row.Session = rawNullableString(plan, "session")
		row.Venue = rawNullableString(plan, "venue")
		row.AccountType = rawNullableString(plan, "account_type")
		row.Side = rawNullableString(plan, "side")
		row.RuleVersion = rawNullableString(plan, "rule_version")
		row.Horizon = rawNullableString(plan, "horizon")
		if trigger, ok := plan["trigger"].(map[string]any); ok && trigger != nil {
			kind, _ := fixtureString(trigger, "kind")
			row.TriggerKind = &kind
			params, _ := json.Marshal(trigger["params"])
			row.TriggerParams = string(params)
		}
		if orderPrice, ok := plan["order_price"].(map[string]any); ok && orderPrice != nil {
			method, _ := fixtureString(orderPrice, "method")
			row.PriceMethod = &method
			row.PriceLower = rawNullableString(orderPrice, "lower_bound")
			row.PriceUpper = rawNullableString(orderPrice, "upper_bound")
			if orderPrice["params"] != nil {
				params, _ := json.Marshal(orderPrice["params"])
				row.PriceParams = string(params)
			}
		}
		if longHorizon, ok := plan["long_horizon"].(map[string]any); ok && longHorizon != nil {
			row.Judgement = rawNullableString(longHorizon, "judgement")
			row.ThesisState = rawNullableString(longHorizon, "thesis_state")
			if value, ok := fixtureString(longHorizon, "next_review_date"); ok {
				parsed, err := time.Parse("2006-01-02", value)
				if err != nil {
					t.Fatal(err)
				}
				row.NextReview = &parsed
			}
		}
	}
	if held, ok := plan["held"]; ok && held != nil {
		encoded, _ := json.Marshal(held)
		row.Held = string(encoded)
	}
	return row
}

func TestAssembleScoringRunFactorValidation(t *testing.T) {
	var summary autotrader.ScoringRunSummary
	atFixtureDecode(t, "candidate-scoring-v1/run.yaml", &summary)
	selected := map[string][]json.RawMessage{"buy": {}, "sell": {}}
	for _, tc := range []struct {
		name, raw string
		want      map[string]autotrader.FactorValidation
		malformed bool
	}{
		{name: "absent"},
		{name: "null", raw: "null"},
		{name: "empty", raw: "{}", want: map[string]autotrader.FactorValidation{}},
		{name: "value", raw: `{"momentum":{"source":"synthetic","source_state":null,"first_stored_session":null}}`,
			want: map[string]autotrader.FactorValidation{"momentum": {Source: "synthetic"}}},
		{name: "malformed", raw: `{"momentum":{"source":123}}`, malformed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := map[string]json.RawMessage{}
			if tc.raw != "" {
				payload["factor_validation"] = json.RawMessage(tc.raw)
			}
			for _, symbol := range []string{"", "123456"} {
				got, err := assembleScoringRun(summary, payload, summary.Market, summary.ID, symbol,
					selected, nil, nil, nil, "", nil, "")
				if tc.malformed {
					assertCanonicalJSONEqual(t, autotrader.ScoringSchemaMismatch(), err)
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				assertCanonicalJSONEqual(t, tc.want, got.FactorValidation)
			}
		})
	}
}

func TestAssembleScoringRunMatchesRecordedFixtures(t *testing.T) {
	for _, fixture := range []string{
		scoringBoardKindsFixture,
		"candidate-scoring-v1/run.yaml",
		"candidate-scoring-v1/symbol.yaml",
	} {
		t.Run(fixture, func(t *testing.T) {
			object := atFixtureObject(t, fixture)
			if fixture == scoringBoardKindsFixture {
				addCurrentScoringRowKinds(object)
			}
			payloadAny := fixtureStoredPayload(object)
			encodedPayload, _ := json.Marshal(payloadAny)
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(encodedPayload, &payload); err != nil {
				t.Fatal(err)
			}
			names := map[string]string{}
			boards, _ := object["boards"].(map[string]any)
			for _, board := range scoringBoards {
				rows, _ := boards[board].([]any)
				for _, rawRow := range rows {
					row, _ := rawRow.(map[string]any)
					if name, ok := fixtureString(row, "name"); ok && name != "" {
						symbol, _ := fixtureString(row, "symbol")
						names[symbol] = name
					}
				}
			}
			plansBySymbol := map[string][]autotrader.DerivedLevelPlan{}
			for _, plan := range fixtureDerivedPlans(object) {
				encoded, _ := json.Marshal(plan)
				var derived autotrader.DerivedLevelPlan
				if err := json.Unmarshal(encoded, &derived); err != nil {
					t.Fatal(err)
				}
				plansBySymbol[derived.Symbol] = append(plansBySymbol[derived.Symbol], derived)
			}
			var summary autotrader.ScoringRunSummary
			encodedObject, _ := json.Marshal(object)
			if err := json.Unmarshal(encodedObject, &summary); err != nil {
				t.Fatal(err)
			}
			market, _ := fixtureString(object, "market")
			runID, _ := fixtureString(object, "run_id")
			symbol := ""
			if fixture == "candidate-scoring-v1/symbol.yaml" {
				symbol = "123456"
			}
			selected, _, err := selectScoringBoards(payload, symbol)
			if err != nil {
				t.Fatal(err)
			}
			var levelPlan *autotrader.ScoringLevelPlan
			if rawLevelPlan, ok := object["level_plan"].(map[string]any); ok && rawLevelPlan != nil {
				encoded, _ := json.Marshal(rawLevelPlan)
				var plan autotrader.ScoringLevelPlan
				if err := json.Unmarshal(encoded, &plan); err != nil {
					t.Fatal(err)
				}
				levelPlan = &plan
			}
			got, err := assembleScoringRun(summary, payload, market, runID, symbol, selected, names,
				map[string]scoringFactorValidation{}, plansBySymbol, "", levelPlan, "")
			if err != nil {
				t.Fatal(err)
			}
			var want autotrader.ScoringRun
			if err := json.Unmarshal(encodedObject, &want); err != nil {
				t.Fatal(err)
			}
			assertCanonicalJSONEqual(t, want, got)
		})
	}
}

func TestMergeStrategyActivityKeepsDBPlanSourcesAndHTTPOthers(t *testing.T) {
	base := autotrader.StrategyActivity{
		StrategyID: "a", Stage: "live", Status: "live_running",
		History: []autotrader.StrategyStageEvent{{Version: 2, Stage: "live"}},
		Signals: []autotrader.StrategyActivityRow{},
		Fills:   []autotrader.StrategyActivityRow{},
		WhyNotBought: map[string][]autotrader.StrategyActivityRow{
			"level_plan_watch_reasons": {{"symbol": []byte(`"005930"`)}},
			"executor_refusals":        {},
		},
		Sources: map[string]autotrader.StrategyActivitySource{
			"planned_orders":           {Available: true, TruncatedMarkets: []string{"kr_nxt"}},
			"level_plan_watch_reasons": {Available: true},
			"execution_children":       {Available: false, Reason: "upstream_http"},
		},
		PlannedOrders:     []autotrader.StrategyActivityRow{{"plan_id": []byte(`90001`)}},
		ExecutionChildren: []autotrader.StrategyActivityRow{},
	}
	remote := autotrader.StrategyActivity{
		StrategyID: "a", Stage: "live", Status: "live_running",
		Signals: []autotrader.StrategyActivityRow{{"source": []byte(`"kis_mock_signal_ledger"`)}},
		Fills:   []autotrader.StrategyActivityRow{{"source": []byte(`"mock_strategy_orders"`)}},
		WhyNotBought: map[string][]autotrader.StrategyActivityRow{
			"level_plan_watch_reasons": {},
			"executor_refusals":        {},
		},
		Sources: map[string]autotrader.StrategyActivitySource{
			"planned_orders":           {Available: true, TruncatedMarkets: []string{}},
			"level_plan_watch_reasons": {Available: true},
			"execution_children":       {Available: true},
			"mock_strategy_orders":     {Available: true},
		},
		PlannedOrders:     []autotrader.StrategyActivityRow{},
		ExecutionChildren: []autotrader.StrategyActivityRow{{"intent_id": []byte(`7`)}},
	}
	merged := MergeStrategyActivity(base, remote)
	if len(merged.Signals) != 1 || len(merged.Fills) != 1 || len(merged.ExecutionChildren) != 1 {
		t.Fatalf("HTTP activity fields were not kept: %+v", merged)
	}
	if len(merged.PlannedOrders) != 1 || merged.Sources["planned_orders"].TruncatedMarkets[0] != "kr_nxt" {
		t.Fatalf("DB planned orders were not kept: %+v %+v", merged.PlannedOrders, merged.Sources["planned_orders"])
	}
	if len(merged.WhyNotBought["level_plan_watch_reasons"]) != 1 || !merged.Sources["execution_children"].Available ||
		!merged.Sources["mock_strategy_orders"].Available {
		t.Fatalf("merged sources = %+v", merged)
	}
}

func activityText(row autotrader.StrategyActivityRow, key string) string {
	raw, ok := row[key]
	if !ok {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err == nil {
		return value
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err == nil {
		return number.String()
	}
	return ""
}
