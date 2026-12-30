-- Stand-in relations so the pgtest queries validate in sqlc. None of them is a migration: the lk_ph_* names are
-- placeholders pgtest swaps for real identifiers at the driver (ident.go), and the rest are system views sqlc does not know.
CREATE TABLE lk_ph_name (
    ctid         text,
    tenant_id    uuid NOT NULL,
    lk_ph_columns text,
    lk_ph_values text,
    matched      boolean,
    lk_ph_all    text
);

CREATE TABLE lk_statement (
    matched boolean NOT NULL
);

CREATE TABLE pg_stats (
    schemaname text,
    tablename  text
);

CREATE TABLE pg_stat_activity (
    pid             int,
    wait_event_type text,
    query           text
);

CREATE TABLE pg_stat_user_indexes (
    relid       oid,
    idx_tup_read bigint
);

CREATE TABLE pg_stat_user_tables (
    relid        oid,
    seq_tup_read bigint
);

-- the catalogs the probes read
CREATE TABLE pg_database (oid oid, datname name);
CREATE TABLE pg_statistic (starelid oid, xmin text);
CREATE TABLE pg_namespace (oid oid, nspname name);
CREATE TABLE pg_class (oid oid, relname name, relnamespace oid, relkind "char", relpages int, reltuples real);
CREATE TABLE pg_index (indexrelid oid, indrelid oid, indkey int2vector, indisunique boolean, indisvalid boolean, indpred text, indexprs text, indnkeyatts int2);
CREATE TABLE pg_attribute (attrelid oid, attname name, attnum int2, atttypid oid, attisdropped boolean, attgenerated "char", attidentity "char");
CREATE TABLE pg_attrdef (adrelid oid, adnum int2, adbin text);

-- the two-array unnest sqlc cannot resolve
CREATE FUNCTION unnest(text[], text[]) RETURNS TABLE (a text, b text) AS $$ SELECT NULL::text, NULL::text $$ LANGUAGE sql;

-- cluster roles, and the table the stamp migration of the shared-server tests makes in its throwaway databases
CREATE TABLE pg_roles (rolname name);
CREATE TABLE public.built (at timestamptz NOT NULL);
CREATE TABLE goose_db_version (version_id bigint NOT NULL);

-- the template table the tail tests copy (testdata/fixtures/tail_rows.sql makes the real one)
CREATE SCHEMA pgtest_tail;
CREATE TABLE pgtest_tail.rows (
    seq       bigint GENERATED ALWAYS AS IDENTITY,
    id        uuid PRIMARY KEY,
    tenant_id uuid NOT NULL,
    parent_id uuid,
    name      text NOT NULL,
    note      text
);
