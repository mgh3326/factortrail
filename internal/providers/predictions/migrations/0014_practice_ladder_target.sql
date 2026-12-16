ALTER TABLE factortrail.chart_practice
    ADD COLUMN ladder_target2 numeric CHECK (
        ladder_target2 IS NULL OR (
            kind IN ('order_block', 'fvg') AND ladder_target2 > 0 AND ladder_target2 < 'Infinity'::numeric AND (
                (direction = 'bull' AND ladder_target2 > target) OR
                (direction = 'bear' AND ladder_target2 < target)
            )
        )
    );
