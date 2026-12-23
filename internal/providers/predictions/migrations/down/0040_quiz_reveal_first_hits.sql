LOCK TABLE factortrail.quiz_reveals IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.quiz_reveals WHERE first_hits IS NOT NULL) THEN
        RAISE EXCEPTION 'quiz first-hit decision migration cannot be reversed while stored first-hit decisions exist'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

ALTER TABLE factortrail.quiz_reveals DROP COLUMN first_hits;
