CREATE TABLE factortrail.bracket_plans (
    plan_id uuid NOT NULL,
    version integer NOT NULL CHECK (version > 0),
    account text NOT NULL CHECK (account IN ('kis_mock', 'kis_live', 'toss_live', 'upbit_live', 'binance_spot_live')),
    market text NOT NULL CHECK (market IN ('kr', 'us', 'crypto')),
    venue text NOT NULL,
    symbol text NOT NULL,
    side text NOT NULL CHECK (side = 'buy'),
    quantity text NOT NULL,
    entry_type text NOT NULL CHECK (entry_type = 'limit'),
    entry_price text NOT NULL,
    entry_trigger text NOT NULL CHECK (entry_trigger IN ('ask_at_or_below', 'none')),
    stop_price text NOT NULL,
    target_price text NOT NULL,
    valid_until timestamptz NOT NULL,
    created_by text NOT NULL CHECK (created_by ~ '^operator:.+$' OR created_by = 'pickle'),
    created_at timestamptz NOT NULL CHECK (created_at < valid_until),
    PRIMARY KEY (plan_id, version)
);

CREATE TABLE factortrail.bracket_plan_approvals (
    approval_id uuid PRIMARY KEY,
    plan_id uuid NOT NULL,
    plan_version integer NOT NULL,
    plan_sha256 text NOT NULL CHECK (plan_sha256 ~ '^[0-9a-f]{64}$'),
    approved_by text NOT NULL CHECK (approved_by ~ '^operator:.+$'),
    channel text NOT NULL CHECK (channel IN ('board', 'pickle')),
    approved_at timestamptz NOT NULL,
    UNIQUE (plan_id, plan_version),
    FOREIGN KEY (plan_id, plan_version) REFERENCES factortrail.bracket_plans (plan_id, version)
);

CREATE TABLE factortrail.bracket_plan_events (
    plan_id uuid PRIMARY KEY,
    plan_version integer NOT NULL,
    event_type text NOT NULL CHECK (event_type IN ('cancelled', 'expired')),
    recorded_by text NOT NULL,
    recorded_at timestamptz NOT NULL,
    FOREIGN KEY (plan_id, plan_version) REFERENCES factortrail.bracket_plans (plan_id, version)
);

CREATE FUNCTION factortrail.reject_bracket_plan_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'bracket plan records are append-only' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER bracket_plans_append_only
    BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.bracket_plans
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.reject_bracket_plan_mutation();
CREATE TRIGGER bracket_plan_approvals_append_only
    BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.bracket_plan_approvals
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.reject_bracket_plan_mutation();
CREATE TRIGGER bracket_plan_events_append_only
    BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.bracket_plan_events
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.reject_bracket_plan_mutation();

ALTER TABLE factortrail.bracket_plans ENABLE ALWAYS TRIGGER bracket_plans_append_only;
ALTER TABLE factortrail.bracket_plan_approvals ENABLE ALWAYS TRIGGER bracket_plan_approvals_append_only;
ALTER TABLE factortrail.bracket_plan_events ENABLE ALWAYS TRIGGER bracket_plan_events_append_only;
