-- Optional question sentence and hints on a quiz item (hk 10324). Both are
-- shown before the reveal. Nullable with no default and no backfill: an item
-- saved without them keeps NULL. The columns sit on the existing append-only
-- table, so its trigger and the serve role's table-level SELECT and INSERT
-- cover them: no new GRANT. The CHECK functions are executable by PUBLIC (this
-- file revokes nothing), which is how the serve role's INSERT evaluates them.

-- One sentence: 1 to 300 characters after trimming, on one line. The trimmed
-- characters are the spaces Go's strings.TrimSpace removes; line breaks are
-- refused outright.
CREATE FUNCTION factortrail.quiz_item_line_ok(v text)
RETURNS boolean
LANGUAGE sql
IMMUTABLE
AS $$
    SELECT char_length(btrim(v, E' \t\u00A0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200A\u202F\u205F\u3000')) BETWEEN 1 AND 300
        AND v !~ E'[\n\u000B\u000C\r\u0085\u2028\u2029]'
$$;

-- One flat array of 1 to 3 such sentences, none NULL.
CREATE FUNCTION factortrail.quiz_item_hints_ok(hints text[])
RETURNS boolean
LANGUAGE sql
IMMUTABLE
AS $$
    SELECT COALESCE(array_ndims(hints), 0) = 1
        AND cardinality(hints) BETWEEN 1 AND 3
        AND (SELECT bool_and(COALESCE(factortrail.quiz_item_line_ok(h), false)) FROM unnest(hints) AS h)
$$;

ALTER TABLE factortrail.quiz_items
    ADD COLUMN question text,
    ADD COLUMN hints text[],
    ADD CONSTRAINT quiz_items_question_line CHECK (question IS NULL OR factortrail.quiz_item_line_ok(question)),
    ADD CONSTRAINT quiz_items_hints CHECK (hints IS NULL OR factortrail.quiz_item_hints_ok(hints));
