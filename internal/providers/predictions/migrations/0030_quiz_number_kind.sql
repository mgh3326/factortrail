-- Quiz number items (hk 9334). Only CHECK constraints widen for the kind: no
-- column, table or grant changes.
ALTER TABLE factortrail.quiz_items
    DROP CONSTRAINT quiz_items_kind,
    ADD CONSTRAINT quiz_items_kind CHECK (kind IN ('identify', 'level', 'yes_no', 'choice', 'plan', 'free', 'outcome_guess', 'number'));
