ALTER TABLE factortrail.chart_practice_top_down
    ADD COLUMN platform text CHECK (platform IN ('tradingview_replay', 'tradingview_paper', 'board', 'other'));
