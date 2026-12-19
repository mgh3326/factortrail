ALTER TABLE factortrail.chart_practice_lines
    DROP CONSTRAINT chart_practice_lines_aligned,
    ADD CONSTRAINT chart_practice_lines_aligned CHECK (
        mod(extract(epoch FROM practice_cursor_at)::numeric, factortrail.tf_seconds(tf)::numeric) = 0
        AND date_trunc('second', t1) = t1
        AND (t2 IS NULL OR date_trunc('second', t2) = t2));
