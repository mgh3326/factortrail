LOCK TABLE factortrail.quiz_questions, factortrail.quiz_ratings,
    factortrail.quiz_save_refusals, factortrail.quiz_requests IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.quiz_requests)
       OR EXISTS (SELECT 1 FROM factortrail.quiz_ratings)
       OR EXISTS (SELECT 1 FROM factortrail.quiz_save_refusals)
       OR EXISTS (SELECT 1 FROM factortrail.quiz_questions WHERE request_id IS NOT NULL) THEN
        RAISE EXCEPTION 'quiz writer migration cannot be reversed while quiz comparison data exists'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

DROP TABLE factortrail.quiz_save_refusals;
DROP TABLE factortrail.quiz_ratings;
DROP INDEX factortrail.quiz_questions_duplicate_idx;
DROP INDEX factortrail.quiz_questions_request_idx;
ALTER TABLE factortrail.quiz_questions DROP COLUMN request_id, DROP COLUMN sealed_window;
DROP TABLE factortrail.quiz_requests;
