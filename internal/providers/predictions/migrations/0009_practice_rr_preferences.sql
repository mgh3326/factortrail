ALTER TABLE factortrail.chart_practice
    ADD COLUMN owner_email text,
    ADD COLUMN rr_side text,
    ADD COLUMN rr_entry numeric,
    ADD COLUMN rr_stop numeric,
    ADD COLUMN rr_target numeric;

ALTER TABLE factortrail.chart_practice_cup_handle
    ADD COLUMN owner_email text,
    ADD COLUMN rr_side text,
    ADD COLUMN rr_entry numeric,
    ADD COLUMN rr_stop numeric,
    ADD COLUMN rr_target numeric;

ALTER TABLE factortrail.chart_practice_diamond
    ADD COLUMN owner_email text,
    ADD COLUMN rr_side text,
    ADD COLUMN rr_entry numeric,
    ADD COLUMN rr_stop numeric,
    ADD COLUMN rr_target numeric;

ALTER TABLE factortrail.chart_practice
    ADD CONSTRAINT chart_practice_rr_fields CHECK (
        (owner_email IS NULL AND rr_side IS NULL AND rr_entry IS NULL AND rr_stop IS NULL AND rr_target IS NULL) OR
        (owner_email IS NOT NULL AND owner_email <> '' AND char_length(owner_email) <= 320 AND
         rr_side IS NOT NULL AND rr_side IN ('long', 'short') AND rr_entry IS NOT NULL AND
         rr_entry > 0 AND rr_entry < 'Infinity'::numeric AND rr_stop IS NOT NULL AND
         rr_stop > 0 AND rr_stop < 'Infinity'::numeric AND rr_target IS NOT NULL AND
         rr_target > 0 AND rr_target < 'Infinity'::numeric AND
         ((rr_side = 'long' AND rr_stop < rr_entry AND rr_target > rr_entry) OR
          (rr_side = 'short' AND rr_stop > rr_entry AND rr_target < rr_entry))));
ALTER TABLE factortrail.chart_practice_cup_handle
    ADD CONSTRAINT chart_practice_cup_handle_rr_fields CHECK (
        (owner_email IS NULL AND rr_side IS NULL AND rr_entry IS NULL AND rr_stop IS NULL AND rr_target IS NULL) OR
        (owner_email IS NOT NULL AND owner_email <> '' AND char_length(owner_email) <= 320 AND
         rr_side IS NOT NULL AND rr_side IN ('long', 'short') AND rr_entry IS NOT NULL AND
         rr_entry > 0 AND rr_entry < 'Infinity'::numeric AND rr_stop IS NOT NULL AND
         rr_stop > 0 AND rr_stop < 'Infinity'::numeric AND rr_target IS NOT NULL AND
         rr_target > 0 AND rr_target < 'Infinity'::numeric AND
         ((rr_side = 'long' AND rr_stop < rr_entry AND rr_target > rr_entry) OR
          (rr_side = 'short' AND rr_stop > rr_entry AND rr_target < rr_entry))));
ALTER TABLE factortrail.chart_practice_diamond
    ADD CONSTRAINT chart_practice_diamond_rr_fields CHECK (
        (owner_email IS NULL AND rr_side IS NULL AND rr_entry IS NULL AND rr_stop IS NULL AND rr_target IS NULL) OR
        (owner_email IS NOT NULL AND owner_email <> '' AND char_length(owner_email) <= 320 AND
         rr_side IS NOT NULL AND rr_side IN ('long', 'short') AND rr_entry IS NOT NULL AND
         rr_entry > 0 AND rr_entry < 'Infinity'::numeric AND rr_stop IS NOT NULL AND
         rr_stop > 0 AND rr_stop < 'Infinity'::numeric AND rr_target IS NOT NULL AND
         rr_target > 0 AND rr_target < 'Infinity'::numeric AND
         ((rr_side = 'long' AND rr_stop < rr_entry AND rr_target > rr_entry) OR
          (rr_side = 'short' AND rr_stop > rr_entry AND rr_target < rr_entry))));

CREATE INDEX chart_practice_owner ON factortrail.chart_practice (owner_email, id DESC) WHERE owner_email IS NOT NULL;
CREATE INDEX chart_practice_cup_handle_owner ON factortrail.chart_practice_cup_handle (owner_email, id DESC) WHERE owner_email IS NOT NULL;
CREATE INDEX chart_practice_diamond_owner ON factortrail.chart_practice_diamond (owner_email, id DESC) WHERE owner_email IS NOT NULL;
CREATE INDEX position_events_actor_idx ON factortrail.position_events (actor, id DESC) WHERE type = 'open';

CREATE TABLE factortrail.rr_record_preferences (
    owner_email text PRIMARY KEY CHECK (owner_email <> '' AND char_length(owner_email) <= 320),
    risk_percent numeric NOT NULL DEFAULT 1 CHECK (risk_percent > 0 AND risk_percent <= 100),
    account_value numeric CHECK (account_value > 0 AND account_value < 'Infinity'::numeric)
);

