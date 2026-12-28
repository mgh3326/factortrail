LOCK TABLE factortrail.quiz_questions IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.quiz_questions WHERE answer_until IS NOT NULL) THEN
        RAISE EXCEPTION 'quiz deadline migration cannot be reversed while answer deadlines exist'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

ALTER TABLE factortrail.quiz_questions DROP COLUMN answer_until;
