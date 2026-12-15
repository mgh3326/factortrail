-- Keep login-owned practice rows out of the shared chart tables used by the
-- previous application image. A rollback therefore cannot reveal private notes
-- or levels through the legacy market/symbol reader.
CREATE TABLE factortrail.chart_practice_private (
    LIKE factortrail.chart_practice INCLUDING DEFAULTS INCLUDING CONSTRAINTS
);
ALTER TABLE factortrail.chart_practice_private
    ALTER COLUMN id SET DEFAULT nextval('factortrail.chart_practice_id_seq'::regclass);
ALTER TABLE factortrail.chart_practice_private ADD PRIMARY KEY (id);
CREATE INDEX chart_practice_private_owner ON factortrail.chart_practice_private (owner_email, id DESC);
CREATE TRIGGER chart_practice_stamp BEFORE INSERT ON factortrail.chart_practice_private
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_practice_stamp();
ALTER TABLE factortrail.chart_practice_private ENABLE ALWAYS TRIGGER chart_practice_stamp;
CREATE TRIGGER chart_practice_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.chart_practice_private
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.chart_practice_append_only();
ALTER TABLE factortrail.chart_practice_private ENABLE ALWAYS TRIGGER chart_practice_append_only;

CREATE TABLE factortrail.chart_practice_cup_handle_private (
    LIKE factortrail.chart_practice_cup_handle INCLUDING DEFAULTS INCLUDING CONSTRAINTS
);
ALTER TABLE factortrail.chart_practice_cup_handle_private ADD PRIMARY KEY (id);
CREATE INDEX chart_practice_cup_handle_private_owner ON factortrail.chart_practice_cup_handle_private (owner_email, id DESC);
CREATE TRIGGER chart_practice_stamp BEFORE INSERT ON factortrail.chart_practice_cup_handle_private
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_practice_stamp();
ALTER TABLE factortrail.chart_practice_cup_handle_private ENABLE ALWAYS TRIGGER chart_practice_stamp;
CREATE TRIGGER chart_practice_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.chart_practice_cup_handle_private
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.chart_practice_append_only();
ALTER TABLE factortrail.chart_practice_cup_handle_private ENABLE ALWAYS TRIGGER chart_practice_append_only;

CREATE TABLE factortrail.chart_practice_diamond_private (
    LIKE factortrail.chart_practice_diamond INCLUDING DEFAULTS INCLUDING CONSTRAINTS
);
ALTER TABLE factortrail.chart_practice_diamond_private ADD PRIMARY KEY (id);
CREATE INDEX chart_practice_diamond_private_owner ON factortrail.chart_practice_diamond_private (owner_email, id DESC);
CREATE TRIGGER chart_practice_stamp BEFORE INSERT ON factortrail.chart_practice_diamond_private
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_practice_stamp();
ALTER TABLE factortrail.chart_practice_diamond_private ENABLE ALWAYS TRIGGER chart_practice_stamp;
CREATE TRIGGER chart_practice_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.chart_practice_diamond_private
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.chart_practice_append_only();
ALTER TABLE factortrail.chart_practice_diamond_private ENABLE ALWAYS TRIGGER chart_practice_append_only;
