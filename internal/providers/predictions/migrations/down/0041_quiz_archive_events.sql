LOCK TABLE factortrail.quiz_archive_events IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.quiz_archive_events) THEN
        RAISE EXCEPTION '0041_quiz_archive_events cannot be reversed while archive events exist'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

DROP TABLE factortrail.quiz_archive_events;
DROP FUNCTION factortrail.quiz_archive_events_stamp();
