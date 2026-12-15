ALTER TABLE factortrail.chart_practice
    ADD COLUMN double_anchors jsonb,
    DROP CONSTRAINT chart_practice_kind_check,
    ADD CONSTRAINT chart_practice_kind_check CHECK (
        kind IN ('order_block', 'fvg', 'other', 'double_bottom', 'double_top')
    ),
    ADD CONSTRAINT chart_practice_double_fields CHECK (
        CASE WHEN kind IN ('double_bottom', 'double_top') THEN
            double_anchors IS NOT NULL AND
            jsonb_typeof(double_anchors) = 'object' AND
            double_anchors ?& ARRAY['First', 'Neck', 'Second', 'FirstShape', 'SecondShape', 'EntryStyle'] AND
            owner_email IS NOT NULL AND rr_side IS NOT NULL AND
            rr_entry IS NOT NULL AND rr_stop IS NOT NULL AND rr_target IS NOT NULL AND
            COALESCE(double_anchors ->> 'FirstShape', '') IN ('adam', 'eve') AND
            COALESCE(double_anchors ->> 'SecondShape', '') IN ('adam', 'eve') AND
            COALESCE(double_anchors ->> 'EntryStyle', '') IN ('next_open', 'retest_limit') AND
            rr_entry = CASE WHEN kind = 'double_bottom' THEN top ELSE bottom END AND
            rr_stop = stop AND rr_target = target AND
            ((kind = 'double_bottom' AND direction = 'bull' AND rr_side = 'long') OR
             (kind = 'double_top' AND direction = 'bear' AND rr_side = 'short'))
        ELSE double_anchors IS NULL END
    );
