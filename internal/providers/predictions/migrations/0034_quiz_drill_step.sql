ALTER TABLE factortrail.quiz_questions ADD COLUMN drill_step text
    CHECK (drill_step IN ('shape', 'stop', 'tp1'));
