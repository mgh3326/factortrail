LOCK TABLE factortrail.criteria, factortrail.criterion_versions IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.criteria) OR
       EXISTS (SELECT 1 FROM factortrail.criterion_versions) THEN
        RAISE EXCEPTION 'criteria migration cannot be reversed while rows exist'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

DROP TABLE factortrail.criterion_versions;
DROP TABLE factortrail.criteria;
DROP FUNCTION factortrail.criterion_stamp();
DROP FUNCTION factortrail.criterion_append_only();
DROP FUNCTION factortrail.criterion_conditions_ok(jsonb);
DROP FUNCTION factortrail.criterion_symbols_ok(jsonb, text);
DROP FUNCTION factortrail.criterion_targets_ok(jsonb);
