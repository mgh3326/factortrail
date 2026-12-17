DROP TABLE factortrail.quiz_save_refusals;
DROP TABLE factortrail.quiz_ratings;
DROP INDEX factortrail.quiz_questions_duplicate_idx;
DROP INDEX factortrail.quiz_questions_request_idx;
ALTER TABLE factortrail.quiz_questions DROP COLUMN request_id, DROP COLUMN sealed_window;
DROP TABLE factortrail.quiz_requests;
