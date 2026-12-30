-- Catalogue probe for the migration round-trip test: every application object a migration left behind.

-- name: ListApplicationObjects :many
WITH app AS (
    SELECT oid, nspname FROM pg_catalog.pg_namespace
    WHERE nspname NOT LIKE 'pg\_%' AND nspname <> 'information_schema'
)
SELECT 'relation'::text AS kind, (app.nspname || '.' || c.relname)::text AS name
FROM pg_catalog.pg_class c JOIN app ON app.oid = c.relnamespace
WHERE c.relname NOT LIKE 'goose\_db\_version%'
  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.objid = c.oid AND d.deptype IN ('e','i') AND d.classid = 'pg_class'::regclass)
UNION ALL
SELECT 'type'::text, (app.nspname || '.' || ty.typname)::text
FROM pg_catalog.pg_type ty JOIN app ON app.oid = ty.typnamespace
WHERE ty.typtype IN ('e','d','r','m')
   OR (ty.typtype = 'c' AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c WHERE c.reltype = ty.oid))
UNION ALL
SELECT 'function'::text, (app.nspname || '.' || p.proname)::text
FROM pg_catalog.pg_proc p JOIN app ON app.oid = p.pronamespace
WHERE NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.objid = p.oid AND d.deptype = 'e')
ORDER BY 1, 2;
