-- What the tail tests put into and read back from pgtest_tail.rows, the template table the tail copies.

-- name: InsertTailTemplateRow :exec
INSERT INTO pgtest_tail.rows (id, tenant_id, parent_id, name, note)
VALUES (sqlc.arg(id), sqlc.arg(tenant_id), sqlc.arg(parent_id), sqlc.arg(name), sqlc.narg(note));

-- name: ListTailRows :many
SELECT id::text AS id, tenant_id::text AS tenant_id, parent_id::text AS parent_id, name, note, seq
FROM pgtest_tail.rows WHERE tenant_id = sqlc.arg(tenant_id) ORDER BY seq;

-- name: CountTailRows :one
SELECT count(*)::bigint AS total,
       (count(*) FILTER (WHERE tenant_id <> ALL(sqlc.arg(companies)::uuid[])))::bigint AS outside
FROM pgtest_tail.rows WHERE tenant_id <> sqlc.arg(template_company);

-- name: TailName :one
SELECT md5(sqlc.arg(seed)::text || sqlc.arg(k)::int || '-' || sqlc.arg(value)::uuid::text)::uuid::text AS name;

-- The lock-wait tests' holder and writer: a transaction-scoped advisory lock on key. The tests prefix a marker comment to
-- this text so RequireQueued can find the one backend waiting on it.
-- name: LockAdvisoryXact :exec
SELECT pg_advisory_xact_lock(sqlc.arg(key)::bigint);
