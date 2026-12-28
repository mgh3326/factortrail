ALTER TABLE factortrail.quiz_questions
    ADD COLUMN answer_until timestamptz,
    ADD CONSTRAINT quiz_questions_answer_cutoff CHECK (answer_until > cutoff_at),
    ADD CONSTRAINT quiz_questions_answer_outcome CHECK (outcome_until IS NULL OR answer_until <= outcome_until);
