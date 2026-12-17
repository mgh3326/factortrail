DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.quiz_items WHERE first_hit IS NOT NULL) THEN
        RAISE EXCEPTION 'quiz first_hit migration cannot be reversed while first_hit declarations exist'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

ALTER TABLE factortrail.quiz_items DROP CONSTRAINT quiz_items_first_hit;
ALTER TABLE factortrail.quiz_items DROP COLUMN first_hit;
