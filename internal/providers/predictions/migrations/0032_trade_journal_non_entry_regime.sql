ALTER TABLE factortrail.trade_journal_non_entries
    ADD COLUMN regime text NOT NULL DEFAULT 'unknown',
    ADD CONSTRAINT trade_journal_non_entries_regime_check CHECK (regime IN ('trend', 'range', 'unknown'));
