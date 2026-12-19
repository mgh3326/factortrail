-- Keep stored drawings intact if the previous alignment rule cannot be restored.
ALTER TABLE factortrail.chart_practice_lines
    DROP CONSTRAINT chart_practice_lines_aligned,
    ADD CONSTRAINT chart_practice_lines_aligned CHECK (
        mod(extract(epoch FROM practice_cursor_at)::numeric, factortrail.tf_seconds(tf)::numeric) = 0
        AND mod(extract(epoch FROM t1)::numeric, factortrail.tf_seconds(tf)::numeric) = 0
        AND (t2 IS NULL OR mod(extract(epoch FROM t2)::numeric, factortrail.tf_seconds(tf)::numeric) = 0));
