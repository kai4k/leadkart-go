-- name: CountOpenInboxRowsByKind :many
-- GET /data-completeness (workbook importer Task 12): the rows that wait OPEN in the company's import
-- inbox, per kind (a kind with none is absent): one row per kind. The open rows' predicate is the
-- open-twin index's (uq_imports_inbox_rows_open_twin: tenant_id, kind, ... WHERE status = 'open').
SELECT kind, count(*)::bigint AS rows
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    status = 'open'
GROUP  BY kind;
