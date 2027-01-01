-- Synthetic fixture only; run in a new disposable database as its owner.
CREATE TABLE public.wick_data_tables (
 slug varchar(80) PRIMARY KEY, created_by varchar(36) NOT NULL, schema_json jsonb NOT NULL
);
CREATE TABLE public.wick_data_table_rows (
 table_slug varchar(80) NOT NULL,
 id bigint NOT NULL,
 data jsonb NOT NULL,
 created_at timestamp with time zone NOT NULL DEFAULT '2026-01-01 UTC',
 updated_at timestamp with time zone NOT NULL DEFAULT '2026-01-01 UTC',
 PRIMARY KEY (table_slug, id)
);
INSERT INTO public.wick_data_tables VALUES ('selected', 'owner-a', '{"columns":[]}'), ('other', 'owner-b', '{}');
INSERT INTO public.wick_data_table_rows(table_slug,id,data) VALUES ('selected',1,'{"value":"seed"}');
