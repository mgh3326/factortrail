CREATE FUNCTION factortrail.criterion_ladder_ok(ladder jsonb) RETURNS boolean
LANGUAGE sql IMMUTABLE STRICT
AS $$
    SELECT CASE jsonb_typeof(ladder)
        WHEN 'null' THEN true
        WHEN 'array' THEN jsonb_array_length(ladder) BETWEEN 1 AND 5 AND (
            SELECT bool_and(CASE WHEN jsonb_typeof(level) = 'object' THEN
                (level - 'position' - 'weight' = '{}'::jsonb
                    AND level ->> 'position' IN ('top', 'mid', 'bottom')
                    AND jsonb_typeof(level -> 'weight') = 'number'
                    AND level -> 'weight' > '0'::jsonb
                    AND level -> 'weight' <= '1'::jsonb) IS TRUE
                ELSE false END)
                AND abs(sum(CASE WHEN jsonb_typeof(level -> 'weight') = 'number'
                    THEN (level -> 'weight')::numeric END) - 1) <= 0.000000000001
            FROM jsonb_array_elements(ladder) AS levels(level)
        )
        ELSE false END
$$;

ALTER TABLE factortrail.criterion_versions
    ADD COLUMN stop_trigger text NOT NULL DEFAULT 'touch' CHECK (stop_trigger IN ('touch', 'close')),
    ADD COLUMN stop_buffer jsonb NOT NULL DEFAULT '{"kind":"none"}' CHECK (
        (CASE
            WHEN stop_buffer = '{"kind":"none"}'::jsonb THEN true
            WHEN jsonb_typeof(stop_buffer) = 'object' AND jsonb_typeof(stop_buffer -> 'value') = 'number' THEN
                stop_buffer - 'kind' - 'value' = '{}'::jsonb
                AND stop_buffer -> 'value' > '0'::jsonb
                AND CASE stop_buffer ->> 'kind'
                    WHEN 'atr' THEN stop_buffer -> 'value' <= '3'::jsonb
                    WHEN 'pct' THEN stop_buffer -> 'value' <= '5'::jsonb
                    ELSE false END
            ELSE false END) IS TRUE
    ),
    ADD COLUMN partial text NOT NULL DEFAULT 'none' CHECK (partial IN ('none', 'half_at_t1_then_stop_to_entry')),
    ADD COLUMN entry_ladder jsonb NOT NULL DEFAULT 'null' CHECK (
        entry_ladder = 'null'::jsonb OR
        (entry_rule = 'limit_at_level' AND factortrail.criterion_ladder_ok(entry_ladder) IS TRUE)
    );
