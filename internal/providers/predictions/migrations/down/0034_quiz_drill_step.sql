LOCK TABLE factortrail.quiz_questions IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.quiz_questions WHERE drill_step IS NOT NULL) THEN
        RAISE EXCEPTION 'quiz drill migration cannot be reversed while authored drill steps exist'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

ALTER TABLE factortrail.quiz_questions DROP COLUMN drill_step;
