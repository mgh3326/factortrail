ALTER TABLE factortrail.quiz_reveals ADD COLUMN first_hits jsonb
    CHECK (first_hits IS NULL OR jsonb_typeof(first_hits) = 'object');
