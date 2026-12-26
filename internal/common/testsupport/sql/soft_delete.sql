-- name: UniqueIndexesCountingDeletedRows :many
-- Every unique index of a soft-deletable table that does not leave deleted rows out (ADR 0027).
SELECT (n.nspname || '.' || i.relname)::text AS index_name
FROM pg_catalog.pg_index x
JOIN pg_catalog.pg_class t ON t.oid = x.indrelid
JOIN pg_catalog.pg_class i ON i.oid = x.indexrelid
JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
WHERE x.indisunique AND NOT x.indisprimary
  AND EXISTS (SELECT 1 FROM pg_catalog.pg_attribute a WHERE a.attrelid = t.oid AND NOT a.attisdropped AND a.attname IN ('is_deleted', 'deleted_at'))
  AND coalesce(pg_catalog.pg_get_expr(x.indpred, x.indrelid), '') !~ '(NOT is_deleted|is_deleted = false|deleted_at IS NULL)'
ORDER BY 1;

-- name: PlantSoftDeleteViolation :exec
-- A soft-deletable table with a unique constraint and a plain unique index (both wrong) and one partial index (right).
DO $$ BEGIN
  CREATE TABLE public.planted (id int PRIMARY KEY, name text, code text UNIQUE, is_deleted boolean NOT NULL);
  CREATE UNIQUE INDEX planted_name ON public.planted (name);
  CREATE UNIQUE INDEX planted_live_name ON public.planted (lower(name)) WHERE NOT is_deleted;
END $$;
