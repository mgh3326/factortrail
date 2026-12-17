-- Quiz first_hit parts (hk 9308): an outcome_guess item may declare the entry,
-- stop and target whose first touch its answer names. The declaration lives on
-- the item, not the key, so a live item can declare it before its outcome
-- exists; the reveal decides it from the stored bars. Existing items keep a
-- NULL declaration. quiz_items stays append-only, and this migration only adds
-- a column.

ALTER TABLE factortrail.quiz_items ADD COLUMN first_hit jsonb;

ALTER TABLE factortrail.quiz_items ADD CONSTRAINT quiz_items_first_hit CHECK (
    first_hit IS NULL OR (kind = 'outcome_guess' AND jsonb_typeof(first_hit) = 'object'));
