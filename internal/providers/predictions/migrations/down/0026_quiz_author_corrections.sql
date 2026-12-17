-- Reverses 0026_quiz_author_corrections. Refused while any correction exists: the
-- corrections are the operator's record of which author a question belongs to.
LOCK TABLE factortrail.quiz_questions, factortrail.quiz_author_corrections IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.quiz_author_corrections) THEN
        RAISE EXCEPTION '0026_quiz_author_corrections cannot be reversed while corrections exist'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

DROP TABLE factortrail.quiz_author_corrections;
DROP FUNCTION factortrail.quiz_author_corrections_stamp();
ALTER TABLE factortrail.quiz_questions DROP CONSTRAINT quiz_questions_author_name;
