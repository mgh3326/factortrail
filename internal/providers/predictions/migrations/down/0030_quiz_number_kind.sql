LOCK TABLE factortrail.quiz_items IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.quiz_items WHERE kind = 'number') THEN
        RAISE EXCEPTION 'quiz number kind migration cannot be reversed while number items exist'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

ALTER TABLE factortrail.quiz_items
    DROP CONSTRAINT quiz_items_kind,
    ADD CONSTRAINT quiz_items_kind CHECK (kind IN ('identify', 'level', 'yes_no', 'choice', 'plan', 'free', 'outcome_guess'));
