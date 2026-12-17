LOCK TABLE factortrail.trade_journal_entries, factortrail.trade_journal_tags IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.trade_journal_entries) OR
       EXISTS (SELECT 1 FROM factortrail.trade_journal_tags) THEN
        RAISE EXCEPTION 'trade journal migration cannot be reversed while rows exist'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

DROP TABLE factortrail.trade_journal_entries;
DROP TABLE factortrail.trade_journal_tags;
DROP SEQUENCE factortrail.trade_journal_entry_id_seq;
DROP FUNCTION factortrail.trade_journal_entries_stamp();
DROP FUNCTION factortrail.trade_journal_entries_setup_tags_ok();
DROP FUNCTION factortrail.trade_journal_entries_append_only();
DROP FUNCTION factortrail.trade_journal_tags_stamp();
DROP FUNCTION factortrail.trade_journal_tags_retire_only();
DROP FUNCTION factortrail.trade_journal_tags_no_delete();
DROP FUNCTION factortrail.trade_journal_targets_ok(numeric[]);
DROP FUNCTION factortrail.trade_journal_tp_levels_ok(jsonb);
