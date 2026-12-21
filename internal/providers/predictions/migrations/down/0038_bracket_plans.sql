LOCK TABLE factortrail.bracket_plans, factortrail.bracket_plan_approvals,
           factortrail.bracket_plan_events IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT FROM factortrail.bracket_plans) THEN
        RAISE EXCEPTION 'migration 0038 cannot be reversed with bracket plan history' USING ERRCODE = '23001';
    END IF;
END;
$$;

DROP TABLE factortrail.bracket_plan_events;
DROP TABLE factortrail.bracket_plan_approvals;
DROP TABLE factortrail.bracket_plans;
DROP FUNCTION factortrail.reject_bracket_plan_mutation();
