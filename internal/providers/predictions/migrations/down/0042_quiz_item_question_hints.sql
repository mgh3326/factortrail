LOCK TABLE factortrail.quiz_items IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.quiz_items WHERE question IS NOT NULL OR hints IS NOT NULL) THEN
        RAISE EXCEPTION 'quiz item text migration cannot be reversed while authored questions or hints exist'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

ALTER TABLE factortrail.quiz_items DROP COLUMN question, DROP COLUMN hints;
DROP FUNCTION factortrail.quiz_item_hints_ok(text[]);
DROP FUNCTION factortrail.quiz_item_line_ok(text);
