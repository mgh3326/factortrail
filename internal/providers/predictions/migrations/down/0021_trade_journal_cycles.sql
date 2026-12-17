LOCK TABLE factortrail.trade_journal_cycles IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.trade_journal_cycles) THEN
        RAISE EXCEPTION '0021_trade_journal_cycles cannot be reversed with cycle history';
    END IF;
END
$$;
DROP TABLE factortrail.trade_journal_cycles;
DROP FUNCTION factortrail.trade_journal_cycles_append_only();
