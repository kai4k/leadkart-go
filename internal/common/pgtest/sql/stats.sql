-- Statistics and read counters the plan gates trust (stats.go, index_read_probe.go, keyprobe.go, lockwait.go). Test infrastructure only.

-- name: CurrentTransactionID :one
SELECT (txid_current() % 4294967296)::bigint;

-- name: MaxStatisticXmin :one
SELECT COALESCE(max(xmin::text::bigint), 0)::bigint FROM pg_statistic WHERE starelid = CAST(@relation::text AS regclass);

-- name: AnalyzeTable :exec
ANALYZE lk_ph_name;

-- name: TableStatistics :many
SELECT format('%I.%I', n.nspname, c.relname)::text AS name, c.relpages::bigint AS pages, c.reltuples::real AS tuples,
       (SELECT count(*) FROM pg_stats s WHERE s.schemaname = n.nspname AND s.tablename = c.relname)::bigint AS stats_rows
FROM   pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE  c.oid = CAST(@relation::text AS regclass);

-- name: ListRelationNames :many
SELECT format('%I.%I', n.nspname, t.relname)::text
FROM   pg_class t JOIN pg_namespace n ON n.oid = t.relnamespace
WHERE  t.relkind IN ('r', 'p') AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast') AND (
         (n.nspname, t.relname) IN (SELECT u.s, u.n FROM unnest(@schemas::text[], @names::text[]) AS u(s, n))
      OR t.relname = ANY(@bare::text[])
      OR t.oid IN (SELECT i.indrelid FROM pg_index i JOIN pg_class ic ON ic.oid = i.indexrelid WHERE ic.relname = ANY(@indexes::text[])));

-- name: ListCurrentStats :many
SELECT format('%I.%I', n.nspname, c.relname)::text AS name, c.reltuples::real AS tuples, c.relpages::bigint AS recorded,
       (pg_relation_size(c.oid) / current_setting('block_size')::bigint)::bigint AS current
FROM   pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE  format('%I.%I', n.nspname, c.relname) = ANY(@tables::text[]);

-- name: SetTransactionRepeatableRead :exec
SET TRANSACTION ISOLATION LEVEL REPEATABLE READ;

-- name: SetLocalCustomPlans :exec
SET LOCAL plan_cache_mode = force_custom_plan;

-- name: UserTupleReads :one
SELECT coalesce(sum(pg_stat_get_xact_tuples_returned(c.oid)), 0)::bigint
FROM   pg_class c
JOIN   pg_namespace n ON n.oid = c.relnamespace
WHERE  c.relkind IN ('r', 'p', 'i', 'm')
AND    n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast');

-- name: RequestTupleReads :one
SELECT (coalesce((SELECT sum(idx_tup_read) FROM pg_stat_user_indexes WHERE relid = CAST(@relation::text AS regclass)), 0)
      + coalesce((SELECT sum(seq_tup_read) FROM pg_stat_user_tables WHERE relid = CAST(@relation::text AS regclass)), 0))::bigint;

-- name: FlushStats :exec
SELECT pg_stat_force_next_flush();

-- name: ListUniqueKeys :many
SELECT c.relname::text AS index_name, array_agg(a.attname::text ORDER BY k.ord)::text[] AS columns
FROM   pg_index i
JOIN   pg_class c ON c.oid = i.indexrelid
CROSS  JOIN LATERAL unnest(i.indkey::int2[]) WITH ORDINALITY AS k(attnum, ord)
JOIN   pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
WHERE  i.indrelid = CAST(@relation::text AS regclass) AND i.indisunique AND i.indisvalid
  AND  i.indpred IS NULL AND i.indexprs IS NULL AND k.ord <= i.indnkeyatts
GROUP  BY c.relname;

-- name: BackendQueuedBehind :one
SELECT EXISTS (
    SELECT 1 FROM pg_stat_activity
    WHERE wait_event_type = 'Lock' AND query LIKE @query_like::text AND @holder::int = ANY (pg_blocking_pids(pid)))::boolean;
