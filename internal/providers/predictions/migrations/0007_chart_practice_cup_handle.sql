-- Manual cup & handle practice rows (hk 9004). The four clicked anchors are
-- nullable columns, so every pre-existing row keeps them NULL. The kind check
-- and the box-shaped price check are replaced in place: PostgreSQL has no
-- "widen a CHECK" operation, and every row valid before this migration is
-- still valid under the replacement. No column, row, table or grant is
-- removed; the change stays in the factortrail schema.

ALTER TABLE factortrail.chart_practice
    ADD COLUMN cup_left_at timestamptz,
    ADD COLUMN cup_left numeric,
    ADD COLUMN cup_bottom_at timestamptz,
    ADD COLUMN cup_bottom numeric,
    ADD COLUMN cup_right_at timestamptz,
    ADD COLUMN cup_right numeric,
    ADD COLUMN cup_handle_at timestamptz,
    ADD COLUMN cup_handle numeric;

ALTER TABLE factortrail.chart_practice
    DROP CONSTRAINT chart_practice_kind_check,
    DROP CONSTRAINT chart_practice_check;

ALTER TABLE factortrail.chart_practice
    ADD CONSTRAINT chart_practice_kind_check CHECK (kind IN ('order_block', 'fvg', 'other', 'cup_handle')),
    ADD CONSTRAINT chart_practice_price_shape CHECK (
        (kind <> 'cup_handle' AND
         ((direction = 'bull' AND stop <= bottom AND target > top) OR
          (direction = 'bear' AND stop >= top AND target < bottom)))
        OR
        (kind = 'cup_handle' AND direction = 'bull' AND target > top)
    ),
    ADD CONSTRAINT chart_practice_cup_anchors CHECK (
        (kind <> 'cup_handle' AND
         cup_left_at IS NULL AND cup_left IS NULL AND
         cup_bottom_at IS NULL AND cup_bottom IS NULL AND
         cup_right_at IS NULL AND cup_right IS NULL AND
         cup_handle_at IS NULL AND cup_handle IS NULL)
        OR
        (kind = 'cup_handle' AND
         cup_left_at IS NOT NULL AND cup_left IS NOT NULL AND
         cup_bottom_at IS NOT NULL AND cup_bottom IS NOT NULL AND
         cup_right_at IS NOT NULL AND cup_right IS NOT NULL AND
         cup_handle_at IS NOT NULL AND cup_handle IS NOT NULL AND
         cup_left > 0 AND cup_left < 'Infinity'::numeric AND
         cup_bottom > 0 AND cup_bottom < 'Infinity'::numeric AND
         cup_right > 0 AND cup_right < 'Infinity'::numeric AND
         cup_handle > 0 AND cup_handle < 'Infinity'::numeric AND
         cup_bottom < LEAST(cup_left, cup_right) AND
         cup_handle < cup_right AND
         cup_left_at < cup_bottom_at AND cup_bottom_at < cup_right_at AND
         cup_right_at < cup_handle_at AND cup_handle_at <= cursor_at)
    );
