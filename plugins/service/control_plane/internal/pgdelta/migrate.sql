-- PostgreSQL 14+, explicitly installed into an isolated Wick database.
-- This migration is intentionally not called at Wick startup.
BEGIN;
CREATE SCHEMA wick_cp_pgdelta;
REVOKE ALL ON SCHEMA wick_cp_pgdelta FROM PUBLIC;

CREATE TABLE wick_cp_pgdelta.capture (
  slug text PRIMARY KEY,
  owner_id text NOT NULL CHECK (owner_id <> ''),
  schema_body jsonb NOT NULL,
  seq bigint NOT NULL DEFAULT 0 CHECK (seq >= 0)
);

CREATE TABLE wick_cp_pgdelta.event (
  slug text NOT NULL REFERENCES wick_cp_pgdelta.capture,
  seq bigint NOT NULL,
  xid xid8 NOT NULL,
  row_id bigint NOT NULL,
  op text NOT NULL CHECK (op IN ('INSERT', 'UPDATE', 'DELETE')),
  row_data jsonb,
  PRIMARY KEY (slug, seq)
);

-- The sequence is allocated by a row UPDATE, not nextval(): rollback cannot
-- leave a hole, and concurrent commits for one stream cannot change order.
CREATE FUNCTION wick_cp_pgdelta.record_row() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog SET timezone = 'UTC' AS $$
DECLARE
  slug_key text;
  row_key bigint;
  contents jsonb;
  selected wick_cp_pgdelta.capture%ROWTYPE;
BEGIN
  IF TG_OP = 'DELETE' THEN
    slug_key := OLD.table_slug;
    row_key := OLD.id;
  ELSE
    slug_key := NEW.table_slug;
    row_key := NEW.id;
    IF TG_OP = 'UPDATE' THEN
      IF OLD.table_slug <> NEW.table_slug OR OLD.id <> NEW.id THEN
        IF EXISTS (SELECT 1 FROM wick_cp_pgdelta.capture WHERE slug IN (OLD.table_slug, NEW.table_slug)) THEN
          RAISE EXCEPTION 'primary key changes are not supported for a captured Wick Data Table';
        END IF;
        RETURN NULL;
      END IF;
      IF OLD IS NOT DISTINCT FROM NEW THEN RETURN NULL; END IF;
    END IF;
    contents := jsonb_build_object('data', NEW.data, 'created_at', NEW.created_at, 'updated_at', NEW.updated_at);
  END IF;

  SELECT * INTO selected FROM wick_cp_pgdelta.capture WHERE slug = slug_key FOR UPDATE;
  IF NOT FOUND THEN RETURN NULL; END IF;
  IF NOT EXISTS (SELECT 1 FROM public.wick_data_tables
      WHERE slug = slug_key AND created_by = selected.owner_id AND schema_json = selected.schema_body) THEN
    RAISE EXCEPTION 'Wick Data Table scope has changed';
  END IF;
  IF contents IS NOT NULL AND octet_length(contents::text) > 262144 THEN
    RAISE EXCEPTION 'Wick Data Table change exceeds the pilot row size limit';
  END IF;

  UPDATE wick_cp_pgdelta.capture SET seq = seq + 1 WHERE slug = slug_key RETURNING seq INTO selected.seq;
  INSERT INTO wick_cp_pgdelta.event VALUES (slug_key, selected.seq, pg_current_xact_id(), row_key, TG_OP, contents);
  RETURN NULL;
END;
$$;

CREATE TRIGGER wick_cp_pgdelta_record_row
  AFTER INSERT OR UPDATE OR DELETE ON public.wick_data_table_rows
  FOR EACH ROW EXECUTE FUNCTION wick_cp_pgdelta.record_row();

CREATE FUNCTION wick_cp_pgdelta.block_truncate() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM wick_cp_pgdelta.capture) THEN
    RAISE EXCEPTION 'TRUNCATE is unsupported while capturing Wick Data Tables';
  END IF;
  RETURN NULL;
END;
$$;

CREATE TRIGGER wick_cp_pgdelta_block_truncate
  BEFORE TRUNCATE ON public.wick_data_table_rows
  FOR EACH STATEMENT EXECUTE FUNCTION wick_cp_pgdelta.block_truncate();

-- Apply is deliberately detached from Wick's live table and user/ACL data.
CREATE TABLE wick_cp_pgdelta.receiver (
  slug text PRIMARY KEY,
  owner_id text NOT NULL CHECK (owner_id <> ''),
  schema_body jsonb NOT NULL,
  seq bigint NOT NULL DEFAULT 0 CHECK (seq >= 0),
  last_digest bytea
);

CREATE TABLE wick_cp_pgdelta.detached_row (
  slug text NOT NULL REFERENCES wick_cp_pgdelta.receiver,
  row_id bigint NOT NULL,
  row_data jsonb NOT NULL,
  PRIMARY KEY (slug, row_id)
);

CREATE FUNCTION wick_cp_pgdelta.read_batch(slug_key text, after_seq bigint)
RETURNS jsonb LANGUAGE plpgsql STABLE SET search_path = pg_catalog AS $$
DECLARE
  selected wick_cp_pgdelta.capture%ROWTYPE;
  chunk record;
  events jsonb := '[]'::jsonb;
  envelope jsonb;
  expected bigint := after_seq;
BEGIN
  IF after_seq IS NULL OR after_seq < 0 THEN RAISE EXCEPTION 'invalid checkpoint'; END IF;
  SELECT c.* INTO STRICT selected FROM wick_cp_pgdelta.capture c
    JOIN public.wick_data_tables t ON t.slug = c.slug AND t.created_by = c.owner_id AND t.schema_json = c.schema_body
    WHERE c.slug = slug_key;
  IF after_seq > selected.seq THEN RAISE EXCEPTION 'checkpoint is ahead of capture'; END IF;
  IF after_seq > 0 AND EXISTS (
    SELECT 1 FROM wick_cp_pgdelta.event a JOIN wick_cp_pgdelta.event b
      ON b.slug = a.slug AND b.seq = a.seq + 1 AND b.xid = a.xid
    WHERE a.slug = slug_key AND a.seq = after_seq
  ) THEN RAISE EXCEPTION 'checkpoint splits a source transaction'; END IF;
  IF after_seq = selected.seq THEN RETURN NULL; END IF;

  FOR chunk IN
    WITH limited AS (
      SELECT * FROM wick_cp_pgdelta.event WHERE slug = slug_key AND seq > after_seq ORDER BY seq LIMIT 257
    )
    SELECT xid, min(seq) AS first_seq, max(seq) AS last_seq,
      jsonb_agg(jsonb_build_object('seq', seq, 'id', row_id, 'op', op, 'row', row_data) ORDER BY seq) AS rows
    FROM limited GROUP BY xid ORDER BY min(seq)
  LOOP
    IF chunk.first_seq <> expected + 1 THEN RAISE EXCEPTION 'capture sequence gap'; END IF;
    IF chunk.last_seq - after_seq > 256 THEN EXIT; END IF;
    envelope := jsonb_build_object('version', 1, 'slug', slug_key, 'owner', selected.owner_id,
      'schema_digest', encode(sha256(convert_to(selected.schema_body::text, 'UTF8')), 'hex'),
      'first', after_seq + 1, 'last', chunk.last_seq, 'events', events || chunk.rows);
    IF octet_length(envelope::text) > 1048576 THEN EXIT; END IF;
    events := events || chunk.rows;
    expected := chunk.last_seq;
  END LOOP;
  IF expected = after_seq THEN RAISE EXCEPTION 'one source transaction exceeds the pilot batch limit'; END IF;
  RETURN jsonb_build_object('version', 1, 'slug', slug_key, 'owner', selected.owner_id,
    'schema_digest', encode(sha256(convert_to(selected.schema_body::text, 'UTF8')), 'hex'),
    'first', after_seq + 1, 'last', expected, 'events', events);
END;
$$;

-- Caller must authenticate and authorize the bytes before this function. No
-- ciphertext, R2 credential, or application authorization is provided here.
CREATE FUNCTION wick_cp_pgdelta.apply_verified(slug_key text, batch jsonb)
RETURNS bigint LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
  target wick_cp_pgdelta.receiver%ROWTYPE;
  first_seq bigint;
  last_seq bigint;
  expected bigint;
  digest bytea;
  ev jsonb;
  row_key bigint;
  body jsonb;
BEGIN
  IF batch IS NULL OR jsonb_typeof(batch) <> 'object' OR octet_length(batch::text) > 1048576
    OR batch->'version' IS DISTINCT FROM '1'::jsonb OR batch->>'slug' IS DISTINCT FROM slug_key
    OR jsonb_typeof(batch->'events') IS DISTINCT FROM 'array'
    OR jsonb_typeof(batch->'first') IS DISTINCT FROM 'number'
    OR jsonb_typeof(batch->'last') IS DISTINCT FROM 'number'
    THEN RAISE EXCEPTION 'invalid delta batch'; END IF;
  first_seq := (batch->>'first')::bigint;
  last_seq := (batch->>'last')::bigint;
  IF first_seq < 1 OR last_seq < first_seq OR last_seq - first_seq >= 256
    OR jsonb_array_length(batch->'events') <> last_seq - first_seq + 1
    THEN RAISE EXCEPTION 'invalid delta sequence bounds'; END IF;

  SELECT * INTO STRICT target FROM wick_cp_pgdelta.receiver WHERE slug = slug_key FOR UPDATE;
  IF batch->>'owner' IS DISTINCT FROM target.owner_id OR batch->>'schema_digest' IS DISTINCT FROM
    encode(sha256(convert_to(target.schema_body::text, 'UTF8')), 'hex') THEN
    RAISE EXCEPTION 'delta scope mismatch';
  END IF;
  digest := sha256(convert_to(batch::text, 'UTF8'));
  IF last_seq = target.seq AND target.last_digest = digest THEN RETURN last_seq; END IF;
  IF first_seq - 1 <> target.seq THEN RAISE EXCEPTION 'delta replay or sequence gap'; END IF;

  expected := first_seq;
  FOR ev IN SELECT value FROM jsonb_array_elements(batch->'events') LOOP
    IF ev->'seq' IS DISTINCT FROM to_jsonb(expected) OR jsonb_typeof(ev->'id') IS DISTINCT FROM 'number'
      THEN RAISE EXCEPTION 'invalid row identity or sequence'; END IF;
    row_key := (ev->>'id')::bigint;
    IF row_key < 1 THEN RAISE EXCEPTION 'invalid row identity'; END IF;
    body := ev->'row';
    IF ev->>'op' = 'DELETE' THEN
      IF body IS DISTINCT FROM 'null'::jsonb THEN RAISE EXCEPTION 'delete contains row data'; END IF;
      DELETE FROM wick_cp_pgdelta.detached_row WHERE slug = slug_key AND row_id = row_key;
    ELSIF ev->>'op' IN ('INSERT', 'UPDATE') THEN
      IF jsonb_typeof(body) IS DISTINCT FROM 'object'
        OR jsonb_typeof(body->'data') IS DISTINCT FROM 'object'
        OR jsonb_typeof(body->'created_at') IS DISTINCT FROM 'string'
        OR jsonb_typeof(body->'updated_at') IS DISTINCT FROM 'string'
        OR (body - ARRAY['data','created_at','updated_at']) <> '{}'::jsonb
        OR octet_length(body::text) > 262144 THEN RAISE EXCEPTION 'invalid row image'; END IF;
      IF ev->>'op' = 'INSERT' THEN
        INSERT INTO wick_cp_pgdelta.detached_row VALUES (slug_key, row_key, body);
      ELSE
        UPDATE wick_cp_pgdelta.detached_row SET row_data = body WHERE slug = slug_key AND row_id = row_key;
      END IF;
    ELSE
      RAISE EXCEPTION 'unrecognized row operation';
    END IF;
    IF NOT FOUND THEN RAISE EXCEPTION 'detached row conflicts with delta'; END IF;
    IF expected <> last_seq THEN expected := expected + 1; END IF;
  END LOOP;
  UPDATE wick_cp_pgdelta.receiver SET seq = last_seq, last_digest = digest WHERE slug = slug_key;
  RETURN last_seq;
END;
$$;

REVOKE EXECUTE ON ALL FUNCTIONS IN SCHEMA wick_cp_pgdelta FROM PUBLIC;
COMMIT;
