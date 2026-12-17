-- Trade journal (hk 9274): versioned, append-only journal entries and owner
-- setup tags. Every save adds a version row for the same entry id; the highest
-- version is the current row, and a delete adds a tombstone version. The serve
-- role is meant to get SELECT and INSERT on entries, and SELECT, INSERT plus
-- UPDATE of retired_at on tags (docs/service.md); the triggers below refuse
-- UPDATE, DELETE and TRUNCATE on entries and DELETE and TRUNCATE on tags.

CREATE SEQUENCE factortrail.trade_journal_entry_id_seq;

-- True for no targets or up to three positive finite prices.
CREATE FUNCTION factortrail.trade_journal_targets_ok(prices numeric[])
RETURNS boolean
LANGUAGE sql
IMMUTABLE
AS $$
    SELECT CASE
        WHEN prices IS NULL THEN false
        WHEN cardinality(prices) = 0 THEN true
        WHEN COALESCE(array_ndims(prices), 0) <> 1 THEN false
        WHEN cardinality(prices) > 3 THEN false
        WHEN array_position(prices, NULL::numeric) IS NOT NULL THEN false
        ELSE (SELECT bool_and(p > 0 AND p < 'Infinity'::numeric) FROM unnest(prices) AS p)
    END
$$;

-- True for an empty array or one to five objects of exact decimal price and
-- weight strings: prices are positive finite, weights are positive and sum to
-- exactly one. Example: [{"price":"110","weight":"0.5"},
-- {"price":"120","weight":"0.5"}].
CREATE FUNCTION factortrail.trade_journal_tp_levels_ok(levels jsonb)
RETURNS boolean
LANGUAGE sql
IMMUTABLE
AS $$
    SELECT CASE
        WHEN levels IS NULL OR jsonb_typeof(levels) <> 'array' THEN false
        WHEN jsonb_array_length(levels) = 0 THEN true
        WHEN jsonb_array_length(levels) > 5 THEN false
        WHEN EXISTS (
            SELECT 1 FROM jsonb_array_elements(levels) AS l
            WHERE COALESCE(jsonb_typeof(l), '') <> 'object'
               OR COALESCE(jsonb_typeof(l->'price'), '') <> 'string'
               OR COALESCE(jsonb_typeof(l->'weight'), '') <> 'string'
               OR COALESCE(l->>'price', '') !~ '^[0-9]+(\.[0-9]+)?$'
               OR COALESCE(l->>'weight', '') !~ '^[0-9]+(\.[0-9]+)?$'
        ) THEN false
        ELSE
            (SELECT bool_and((l->>'price')::numeric > 0 AND (l->>'price')::numeric < 'Infinity'::numeric
                             AND (l->>'weight')::numeric > 0 AND (l->>'weight')::numeric <= 1)
             FROM jsonb_array_elements(levels) AS l)
            AND (SELECT sum((l->>'weight')::numeric) FROM jsonb_array_elements(levels) AS l) = 1
    END
$$;

CREATE TABLE factortrail.trade_journal_entries (
    entry_id      bigint NOT NULL DEFAULT nextval('factortrail.trade_journal_entry_id_seq'::regclass),
    version       integer NOT NULL,
    owner_email   text NOT NULL,
    -- manual here; live and practice are reserved for the import ticket.
    source        text NOT NULL,
    source_ref    text,
    market        text NOT NULL,
    symbol        text NOT NULL,
    side          text NOT NULL,
    opened_at     timestamptz NOT NULL,
    closed_at     timestamptz,
    entry_price   numeric NOT NULL,
    exit_price    numeric,
    initial_stop  numeric NOT NULL,
    targets       numeric[] NOT NULL DEFAULT '{}',
    tp_levels     jsonb NOT NULL DEFAULT '[]'::jsonb,
    quantity      numeric NOT NULL,
    fee           numeric NOT NULL,
    pnl           numeric,
    currency      text NOT NULL,
    emotion       text,
    style         text,
    -- Fixed evidence keys from 0015 plus this owner's trade_journal_tags labels.
    setup_tags    text[] NOT NULL DEFAULT '{}',
    entry_reason  text NOT NULL DEFAULT '',
    exit_reason   text NOT NULL DEFAULT '',
    lesson        text NOT NULL DEFAULT '',
    review_state  text NOT NULL DEFAULT 'draft',
    reviewed_at   timestamptz,
    saved_at      timestamptz NOT NULL DEFAULT clock_timestamp(),
    deleted       boolean NOT NULL DEFAULT false,
    PRIMARY KEY (entry_id, version),
    CONSTRAINT trade_journal_entries_version CHECK (version > 0),
    CONSTRAINT trade_journal_entries_owner CHECK (char_length(owner_email) BETWEEN 1 AND 320),
    CONSTRAINT trade_journal_entries_source CHECK (source IN ('manual', 'live', 'practice')),
    CONSTRAINT trade_journal_entries_source_ref CHECK (source_ref IS NULL OR char_length(source_ref) BETWEEN 1 AND 200),
    CONSTRAINT trade_journal_entries_market CHECK (market IN ('upbit', 'binance', 'kr', 'us')),
    CONSTRAINT trade_journal_entries_symbol CHECK (char_length(symbol) BETWEEN 1 AND 64),
    CONSTRAINT trade_journal_entries_side CHECK (side IN ('long', 'short')),
    CONSTRAINT trade_journal_entries_closed CHECK (closed_at IS NULL OR closed_at >= opened_at),
    CONSTRAINT trade_journal_entries_entry_price CHECK (entry_price > 0 AND entry_price < 'Infinity'::numeric),
    CONSTRAINT trade_journal_entries_exit_price CHECK (exit_price IS NULL OR (exit_price > 0 AND exit_price < 'Infinity'::numeric)),
    CONSTRAINT trade_journal_entries_initial_stop CHECK (initial_stop > 0 AND initial_stop < 'Infinity'::numeric),
    CONSTRAINT trade_journal_entries_stop_side CHECK (
        (side = 'long' AND initial_stop < entry_price) OR
        (side = 'short' AND initial_stop > entry_price)
    ),
    CONSTRAINT trade_journal_entries_targets CHECK (factortrail.trade_journal_targets_ok(targets)),
    CONSTRAINT trade_journal_entries_tp_levels CHECK (factortrail.trade_journal_tp_levels_ok(tp_levels)),
    CONSTRAINT trade_journal_entries_quantity CHECK (quantity > 0 AND quantity < 'Infinity'::numeric),
    CONSTRAINT trade_journal_entries_fee CHECK (fee >= 0 AND fee < 'Infinity'::numeric),
    CONSTRAINT trade_journal_entries_pnl CHECK (pnl IS NULL OR (pnl > '-Infinity'::numeric AND pnl < 'Infinity'::numeric)),
    CONSTRAINT trade_journal_entries_currency CHECK (char_length(currency) BETWEEN 1 AND 16),
    CONSTRAINT trade_journal_entries_emotion CHECK (emotion IS NULL OR emotion IN ('calm', 'confident', 'impatient', 'anxious')),
    CONSTRAINT trade_journal_entries_style CHECK (style IS NULL OR style IN ('scalp', 'swing', 'position')),
    CONSTRAINT trade_journal_entries_setup_tags CHECK (
        array_position(setup_tags, NULL::text) IS NULL AND cardinality(setup_tags) BETWEEN 0 AND 10
    ),
    CONSTRAINT trade_journal_entries_reasons CHECK (
        char_length(entry_reason) <= 2000 AND char_length(exit_reason) <= 2000 AND char_length(lesson) <= 2000
    ),
    CONSTRAINT trade_journal_entries_review CHECK (
        review_state IN ('draft', 'written', 'reviewed') AND
        ((review_state = 'reviewed') = (reviewed_at IS NOT NULL))
    )
);

CREATE TABLE factortrail.trade_journal_tags (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner_email  text NOT NULL,
    label        text NOT NULL,
    saved_at     timestamptz NOT NULL DEFAULT clock_timestamp(),
    retired_at   timestamptz,
    CONSTRAINT trade_journal_tags_owner CHECK (char_length(owner_email) BETWEEN 1 AND 320),
    CONSTRAINT trade_journal_tags_label CHECK (char_length(label) BETWEEN 1 AND 20 AND label = btrim(label)),
    CONSTRAINT trade_journal_tags_retired CHECK (retired_at IS NULL OR retired_at >= saved_at)
);

-- Server clock stamps saved_at and reviewed_at, and the version chain must be
-- contiguous: version 1 starts an entry, version N requires version N-1 with
-- the same owner and requires that version not to be a tombstone.
CREATE FUNCTION factortrail.trade_journal_entries_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    prev_owner text;
    prev_deleted boolean;
BEGIN
    NEW.saved_at := clock_timestamp();
    IF NEW.review_state = 'reviewed' THEN
        NEW.reviewed_at := clock_timestamp();
    ELSE
        NEW.reviewed_at := NULL;
    END IF;
    IF NEW.version = 1 THEN
        IF NEW.deleted THEN
            RAISE EXCEPTION 'trade_journal_entries version 1 cannot be a tombstone'
                USING ERRCODE = 'check_violation', CONSTRAINT = 'trade_journal_entries_version';
        END IF;
    ELSE
        SELECT owner_email, deleted INTO prev_owner, prev_deleted
        FROM factortrail.trade_journal_entries
        WHERE entry_id = NEW.entry_id AND version = NEW.version - 1;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'trade_journal_entries version % requires version % of entry %',
                NEW.version, NEW.version - 1, NEW.entry_id
                USING ERRCODE = 'check_violation', CONSTRAINT = 'trade_journal_entries_version';
        END IF;
        IF translate(prev_owner, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
            <> translate(NEW.owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') THEN
            RAISE EXCEPTION 'trade_journal_entries owner cannot change across versions'
                USING ERRCODE = 'check_violation', CONSTRAINT = 'trade_journal_entries_owner';
        END IF;
        IF prev_deleted THEN
            RAISE EXCEPTION 'trade_journal_entries entry % is deleted', NEW.entry_id
                USING ERRCODE = 'check_violation', CONSTRAINT = 'trade_journal_entries_deleted';
        END IF;
    END IF;
    RETURN NEW;
END
$$;

-- Every setup tag is one of the fixed evidence keys from 0015 or an owner tag
-- label in trade_journal_tags (active or retired), with no duplicates.
CREATE FUNCTION factortrail.trade_journal_entries_setup_tags_ok() RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    tag text;
    seen text[] := '{}';
BEGIN
    IF NEW.setup_tags IS NULL THEN
        RETURN NEW;
    END IF;
    FOREACH tag IN ARRAY NEW.setup_tags LOOP
        IF tag IS NULL OR tag = '' OR char_length(tag) > 20 OR tag = ANY(seen) THEN
            RAISE EXCEPTION 'trade_journal_entries setup_tags has an invalid or duplicate tag'
                USING ERRCODE = 'check_violation', CONSTRAINT = 'trade_journal_entries_setup_tags';
        END IF;
        IF NOT (tag = ANY (ARRAY['htf_trend_agrees', 'htf_zone', 'order_block', 'fvg', 'fakeout',
                'sweep', 'level', 'channel', 'pattern', 'other']::text[])) AND NOT EXISTS (
            SELECT 1 FROM factortrail.trade_journal_tags t
            WHERE translate(t.owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
                = translate(NEW.owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
              AND t.label = tag
        ) THEN
            RAISE EXCEPTION 'trade_journal_entries setup tag % is not in the evidence vocabulary or owner tags', tag
                USING ERRCODE = 'check_violation', CONSTRAINT = 'trade_journal_entries_setup_tags';
        END IF;
        seen := seen || tag;
    END LOOP;
    RETURN NEW;
END
$$;

CREATE FUNCTION factortrail.trade_journal_entries_append_only() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'factortrail.trade_journal_entries is append-only (% refused)', TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

-- Owner tags: server clock stamps saved_at, labels cannot reuse a fixed
-- evidence key, an active label is unique per owner (case-insensitive), and
-- one owner has at most 30 active tags.
CREATE FUNCTION factortrail.trade_journal_tags_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.saved_at := clock_timestamp();
    NEW.retired_at := NULL;
    PERFORM pg_advisory_xact_lock(1718895476, hashtext(lower(btrim(NEW.owner_email))));
    IF lower(NEW.label) = ANY (ARRAY['htf_trend_agrees', 'htf_zone', 'order_block', 'fvg', 'fakeout',
            'sweep', 'level', 'channel', 'pattern', 'other']::text[]) THEN
        RAISE EXCEPTION 'trade_journal_tags label % conflicts with the evidence vocabulary', NEW.label
            USING ERRCODE = 'check_violation', CONSTRAINT = 'trade_journal_tags_label';
    END IF;
    IF EXISTS (
        SELECT 1 FROM factortrail.trade_journal_tags t
        WHERE translate(t.owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
            = translate(NEW.owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
          AND t.retired_at IS NULL AND lower(t.label) = lower(NEW.label)
    ) THEN
        RAISE EXCEPTION 'trade_journal_tags already has an active label % for this owner', NEW.label
            USING ERRCODE = 'check_violation', CONSTRAINT = 'trade_journal_tags_duplicate';
    END IF;
    IF (
        SELECT count(*) FROM factortrail.trade_journal_tags t
        WHERE translate(t.owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
            = translate(NEW.owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
          AND t.retired_at IS NULL
    ) >= 30 THEN
        RAISE EXCEPTION 'trade_journal_tags allows at most 30 active tags per owner'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'trade_journal_tags_limit';
    END IF;
    RETURN NEW;
END
$$;

CREATE FUNCTION factortrail.trade_journal_tags_retire_only() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF OLD.retired_at IS NOT NULL THEN
        RAISE EXCEPTION 'factortrail.trade_journal_tags is insert and retire only (tag % is already retired)', OLD.id
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF NEW.retired_at IS NULL OR
        (NEW.id, NEW.owner_email, NEW.label, NEW.saved_at) IS DISTINCT FROM
        (OLD.id, OLD.owner_email, OLD.label, OLD.saved_at)
    THEN
        RAISE EXCEPTION 'factortrail.trade_journal_tags is insert and retire only (UPDATE of retired_at alone)'
            USING ERRCODE = 'restrict_violation';
    END IF;
    NEW.retired_at := clock_timestamp();
    RETURN NEW;
END
$$;

CREATE FUNCTION factortrail.trade_journal_tags_no_delete() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'factortrail.trade_journal_tags is insert and retire only (% refused)', TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

CREATE TRIGGER trade_journal_entries_stamp BEFORE INSERT ON factortrail.trade_journal_entries
    FOR EACH ROW EXECUTE FUNCTION factortrail.trade_journal_entries_stamp();
ALTER TABLE factortrail.trade_journal_entries ENABLE ALWAYS TRIGGER trade_journal_entries_stamp;

CREATE TRIGGER trade_journal_entries_setup_tags_ok BEFORE INSERT ON factortrail.trade_journal_entries
    FOR EACH ROW EXECUTE FUNCTION factortrail.trade_journal_entries_setup_tags_ok();
ALTER TABLE factortrail.trade_journal_entries ENABLE ALWAYS TRIGGER trade_journal_entries_setup_tags_ok;

CREATE TRIGGER trade_journal_entries_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.trade_journal_entries
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.trade_journal_entries_append_only();
ALTER TABLE factortrail.trade_journal_entries ENABLE ALWAYS TRIGGER trade_journal_entries_append_only;

CREATE TRIGGER trade_journal_tags_stamp BEFORE INSERT ON factortrail.trade_journal_tags
    FOR EACH ROW EXECUTE FUNCTION factortrail.trade_journal_tags_stamp();
ALTER TABLE factortrail.trade_journal_tags ENABLE ALWAYS TRIGGER trade_journal_tags_stamp;

CREATE TRIGGER trade_journal_tags_retire_only BEFORE UPDATE ON factortrail.trade_journal_tags
    FOR EACH ROW EXECUTE FUNCTION factortrail.trade_journal_tags_retire_only();
ALTER TABLE factortrail.trade_journal_tags ENABLE ALWAYS TRIGGER trade_journal_tags_retire_only;

CREATE TRIGGER trade_journal_tags_no_delete BEFORE DELETE OR TRUNCATE ON factortrail.trade_journal_tags
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.trade_journal_tags_no_delete();
ALTER TABLE factortrail.trade_journal_tags ENABLE ALWAYS TRIGGER trade_journal_tags_no_delete;

CREATE INDEX trade_journal_entries_owner
    ON factortrail.trade_journal_entries (translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz'), entry_id DESC, version DESC);

CREATE INDEX trade_journal_tags_owner
    ON factortrail.trade_journal_tags (translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz'), id);

CREATE UNIQUE INDEX trade_journal_tags_active_label
    ON factortrail.trade_journal_tags (translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz'), lower(label))
    WHERE retired_at IS NULL;
