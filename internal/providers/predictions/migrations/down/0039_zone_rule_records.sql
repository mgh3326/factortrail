LOCK TABLE factortrail.zone_rule_scans, factortrail.zone_rule_candidates,
           factortrail.zone_rule_outcomes IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT FROM factortrail.zone_rule_scans)
        OR EXISTS (SELECT FROM factortrail.zone_rule_candidates)
        OR EXISTS (SELECT FROM factortrail.zone_rule_outcomes) THEN
        RAISE EXCEPTION 'migration 0039 cannot be reversed with zone rule records' USING ERRCODE = '23001';
    END IF;
END;
$$;

DROP TABLE factortrail.zone_rule_outcomes;
DROP TABLE factortrail.zone_rule_candidates;
DROP TABLE factortrail.zone_rule_scans;
DROP FUNCTION factortrail.reject_zone_rule_mutation();
