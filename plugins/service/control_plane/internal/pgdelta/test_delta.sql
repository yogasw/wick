SET timezone TO UTC;
-- After the fixture and migration. This proof uses one disposable server;
-- the detached target is separate storage, never the live Wick table.
INSERT INTO wick_cp_pgdelta.capture(slug, owner_id, schema_body)
 SELECT slug, created_by, schema_json FROM public.wick_data_tables WHERE slug = 'selected' AND created_by = 'owner-a';
INSERT INTO wick_cp_pgdelta.receiver(slug, owner_id, schema_body)
 SELECT slug, owner_id, schema_body FROM wick_cp_pgdelta.capture;
INSERT INTO wick_cp_pgdelta.detached_row
 SELECT table_slug, id, jsonb_build_object('data',data,'created_at',created_at,'updated_at',updated_at)
 FROM public.wick_data_table_rows WHERE table_slug = 'selected';

BEGIN;
INSERT INTO public.wick_data_table_rows(table_slug,id,data) VALUES ('selected',77,'{"uncommitted":true}');
ROLLBACK;
BEGIN;
UPDATE public.wick_data_table_rows SET data = '{"edited":true}' WHERE table_slug = 'selected' AND id = 1;
INSERT INTO public.wick_data_table_rows(table_slug,id,data)
 VALUES ('selected',2,'{"value":2}'), ('selected',3,'{"value":3}'), ('other',1,'{"private":"never captured"}');
COMMIT;
DELETE FROM public.wick_data_table_rows WHERE table_slug = 'selected' AND id IN (1,3);

DO $$
DECLARE b jsonb;
BEGIN
  b := wick_cp_pgdelta.read_batch('selected',0);
  ASSERT (b->>'first')::int = 1 AND (b->>'last')::int = 5;
  ASSERT NOT (b::text LIKE '%never captured%' OR b::text LIKE '%uncommitted%');
  ASSERT b->'events'->3->'row' = 'null'::jsonb;
  ASSERT (b->'events'->3->>'id')::int IN (1,3) AND (b->'events'->4->>'id')::int IN (1,3);
  ASSERT (b->'events'->3->>'id') <> (b->'events'->4->>'id');
  BEGIN
    PERFORM wick_cp_pgdelta.read_batch('selected',1);
    RAISE EXCEPTION 'accepted a broken source boundary' USING ERRCODE = 'XX000';
  EXCEPTION WHEN SQLSTATE 'P0001' THEN NULL; END;
  BEGIN
    PERFORM wick_cp_pgdelta.apply_verified('selected', b || '{"owner":"wrong"}');
    RAISE EXCEPTION 'accepted wrong owner' USING ERRCODE = 'XX000';
  EXCEPTION WHEN SQLSTATE 'P0001' THEN NULL; END;
  BEGIN
    PERFORM wick_cp_pgdelta.apply_verified('selected', jsonb_set(b,'{events,4,id}','999'::jsonb));
    RAISE EXCEPTION 'accepted unexpected delete' USING ERRCODE = 'XX000';
  EXCEPTION WHEN SQLSTATE 'P0001' THEN NULL; END;
  ASSERT (SELECT seq FROM wick_cp_pgdelta.receiver WHERE slug='selected') = 0;
  ASSERT (SELECT count(*) FROM wick_cp_pgdelta.detached_row) = 1;
  ASSERT (SELECT row_data->'data' FROM wick_cp_pgdelta.detached_row WHERE row_id=1) = '{"value":"seed"}';
  ASSERT wick_cp_pgdelta.apply_verified('selected', b) = 5;
  ASSERT wick_cp_pgdelta.apply_verified('selected', b) = 5;
  BEGIN
    PERFORM wick_cp_pgdelta.apply_verified('selected', b || '{"extra":1}');
    RAISE EXCEPTION 'accepted conflicting replay' USING ERRCODE = 'XX000';
  EXCEPTION WHEN SQLSTATE 'P0001' THEN NULL; END;
  ASSERT (SELECT count(*) FROM wick_cp_pgdelta.detached_row) = 1;
  ASSERT (SELECT row_data->'data' FROM wick_cp_pgdelta.detached_row WHERE row_id=2)
    = (SELECT data FROM public.wick_data_table_rows WHERE table_slug='selected' AND id=2);
  ASSERT wick_cp_pgdelta.read_batch('selected',5) IS NULL;
  BEGIN
    TRUNCATE public.wick_data_table_rows;
    RAISE EXCEPTION 'accepted uncaptured truncate' USING ERRCODE = 'XX000';
  EXCEPTION WHEN SQLSTATE 'P0001' THEN NULL; END;
END;
$$;

-- Keep a whole source transaction together when the next one cannot fit.
INSERT INTO public.wick_data_table_rows(table_slug,id,data)
 SELECT 'selected',n,'{}' FROM generate_series(101,300) n;
INSERT INTO public.wick_data_table_rows(table_slug,id,data)
 SELECT 'selected',n,'{}' FROM generate_series(301,400) n;
DO $$
DECLARE b jsonb;
BEGIN
  b := wick_cp_pgdelta.read_batch('selected',5);
  ASSERT (b->>'last')::int = 205;
  ASSERT jsonb_array_length(b->'events') = 200;
  ASSERT wick_cp_pgdelta.apply_verified('selected',b) = 205;
  b := wick_cp_pgdelta.read_batch('selected',205);
  ASSERT jsonb_array_length(b->'events') = 100;
  ASSERT wick_cp_pgdelta.apply_verified('selected',b) = 305;
  ASSERT NOT EXISTS (
    SELECT 1 FROM
      (SELECT id, jsonb_build_object('data',data,'created_at',created_at,'updated_at',updated_at) AS body
       FROM public.wick_data_table_rows WHERE table_slug='selected') AS source_rows
    FULL JOIN
      (SELECT row_id, row_data FROM wick_cp_pgdelta.detached_row WHERE slug='selected') AS restored
      ON source_rows.id = restored.row_id
    WHERE source_rows.id IS NULL OR restored.row_id IS NULL OR source_rows.body <> restored.row_data
  ), 'detached restore must exactly equal every selected row';

END;
$$;

UPDATE public.wick_data_table_rows SET data=data WHERE table_slug='selected' AND id=2;
DO $$
BEGIN
  ASSERT (SELECT seq FROM wick_cp_pgdelta.capture WHERE slug='selected') = 305;
END;
$$;
INSERT INTO public.wick_data_table_rows(table_slug,id,data)
 SELECT 'selected',n,jsonb_build_object('large', repeat('x', 250000)) FROM generate_series(401,405) n;
DO $$
BEGIN
  BEGIN
    PERFORM wick_cp_pgdelta.read_batch('selected',305);
    RAISE EXCEPTION 'accepted an oversized payload' USING ERRCODE = 'XX000';
  EXCEPTION WHEN SQLSTATE 'P0001' THEN NULL; END;
  -- Isolate the next assertion from the prior deliberately blocked stream.
  DELETE FROM wick_cp_pgdelta.event WHERE slug='selected' AND seq > 305;
  UPDATE wick_cp_pgdelta.capture SET seq=305 WHERE slug='selected';
END;
$$;
INSERT INTO public.wick_data_table_rows(table_slug,id,data)
 SELECT 'selected',n,'{}' FROM generate_series(501,800) n;
DO $$
BEGIN
  BEGIN
    PERFORM wick_cp_pgdelta.read_batch('selected',305);
    RAISE EXCEPTION 'accepted an oversized transaction' USING ERRCODE = 'XX000';
  EXCEPTION WHEN SQLSTATE 'P0001' THEN NULL; END;
  UPDATE public.wick_data_tables SET created_by='new-owner' WHERE slug='selected';
  BEGIN
    PERFORM wick_cp_pgdelta.read_batch('selected',305);
    RAISE EXCEPTION 'exported after owner drift' USING ERRCODE = 'XX000';
  EXCEPTION WHEN no_data_found THEN NULL; END;
END;
$$;
