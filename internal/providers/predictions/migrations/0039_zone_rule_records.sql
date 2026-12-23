-- The forward record of a zone rule: each hour looked at, each zone found and
-- each zone's final outcome. Rows are written once and never changed.

CREATE TABLE factortrail.zone_rule_scans (
    rule text NOT NULL CHECK (rule <> ''),
    symbol text NOT NULL CHECK (symbol <> ''),
    hours_through timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (rule, symbol, hours_through)
);

CREATE TABLE factortrail.zone_rule_candidates (
    rule text NOT NULL CHECK (rule <> ''),
    symbol text NOT NULL CHECK (symbol <> ''),
    formed_open timestamptz NOT NULL,
    confirmed_at timestamptz NOT NULL,
    top numeric NOT NULL,
    mid numeric NOT NULL,
    bottom numeric NOT NULL,
    stop numeric NOT NULL,
    average numeric NOT NULL,
    risk numeric NOT NULL,
    stop_percent numeric NOT NULL,
    first_seen_at timestamptz NOT NULL,
    backfilled boolean NOT NULL,
    PRIMARY KEY (rule, symbol, formed_open),
    CONSTRAINT zone_rule_candidates_confirmed CHECK (confirmed_at - formed_open = interval '1 hour'),
    CONSTRAINT zone_rule_candidates_prices CHECK (
        stop > 0 AND stop <= bottom AND bottom < mid AND mid < top
        AND average > bottom AND average < top AND risk = average - stop AND stop_percent > 0),
    CONSTRAINT zone_rule_candidates_backfilled CHECK (backfilled = (first_seen_at - confirmed_at > interval '2 hours'))
);

CREATE TABLE factortrail.zone_rule_outcomes (
    rule text NOT NULL,
    symbol text NOT NULL,
    formed_open timestamptz NOT NULL,
    state text NOT NULL CHECK (state IN ('closed', 'unfilled', 'gap_minutes')),
    exit text CHECK (exit IN ('stopped', 't1_be', 't1_t2', 't1_expiry', 'expiry_open')),
    touch_open timestamptz,
    t1 numeric NOT NULL CHECK (t1 > 0),
    reward numeric NOT NULL,
    eligible boolean NOT NULL,
    reason text NOT NULL CHECK (reason IN ('', 'stop_too_small', 'target_not_above_zone', 'reward_too_small')),
    gross_r numeric,
    net_r numeric,
    executions jsonb NOT NULL CHECK (jsonb_typeof(executions) = 'array'),
    resolved_as_of timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (rule, symbol, formed_open),
    FOREIGN KEY (rule, symbol, formed_open) REFERENCES factortrail.zone_rule_candidates (rule, symbol, formed_open),
    CONSTRAINT zone_rule_outcomes_eligible CHECK (eligible = (reason = '')),
    CONSTRAINT zone_rule_outcomes_exit CHECK ((state = 'closed') = (exit IS NOT NULL)),
    CONSTRAINT zone_rule_outcomes_r CHECK ((state = 'gap_minutes') = (gross_r IS NULL) AND (gross_r IS NULL) = (net_r IS NULL)),
    CONSTRAINT zone_rule_outcomes_closed CHECK (state <> 'closed' OR executions <> '[]'::jsonb),
    CONSTRAINT zone_rule_outcomes_unfilled CHECK (state <> 'unfilled' OR (executions = '[]'::jsonb AND gross_r = 0 AND net_r = 0))
);

CREATE FUNCTION factortrail.reject_zone_rule_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'zone rule records are append-only' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER zone_rule_scans_append_only
    BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.zone_rule_scans
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.reject_zone_rule_mutation();
CREATE TRIGGER zone_rule_candidates_append_only
    BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.zone_rule_candidates
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.reject_zone_rule_mutation();
CREATE TRIGGER zone_rule_outcomes_append_only
    BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.zone_rule_outcomes
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.reject_zone_rule_mutation();

ALTER TABLE factortrail.zone_rule_scans ENABLE ALWAYS TRIGGER zone_rule_scans_append_only;
ALTER TABLE factortrail.zone_rule_candidates ENABLE ALWAYS TRIGGER zone_rule_candidates_append_only;
ALTER TABLE factortrail.zone_rule_outcomes ENABLE ALWAYS TRIGGER zone_rule_outcomes_append_only;
