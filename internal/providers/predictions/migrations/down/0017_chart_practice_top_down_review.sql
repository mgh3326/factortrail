LOCK TABLE factortrail.chart_practice_top_down, factortrail.chart_practice_top_down_review IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.chart_practice_top_down_review) OR
       EXISTS (SELECT 1 FROM factortrail.chart_practice_top_down WHERE source <> 'board' OR session_ref <> '') THEN
        RAISE EXCEPTION 'chart_practice_top_down_review migration cannot be reversed while rows exist'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

DROP TABLE factortrail.chart_practice_top_down_review;
ALTER TABLE factortrail.chart_practice_top_down
    DROP COLUMN source,
    DROP COLUMN session_ref;
