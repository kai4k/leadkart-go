-- The statements TestSortGate_* plans: lists over a throwaway table, idx_sortgate_tenant_name the only
-- index that leads with tenant_id.

-- name: ListItemsByName :many
SELECT id FROM pgtest_sortgate.items
WHERE tenant_id = sqlc.arg(tenant_id)
  AND (name, id) > (sqlc.arg(after_name)::text, sqlc.arg(after_id)::uuid)
ORDER BY name, id
LIMIT sqlc.arg(page_limit);

-- name: ListItemsByLabel :many
SELECT id FROM pgtest_sortgate.items
WHERE label = sqlc.arg(label)::text
LIMIT 10;

-- name: ListItemsByLowerName :many
SELECT id FROM pgtest_sortgate.items
WHERE tenant_id = sqlc.arg(tenant_id)
ORDER BY lower(name), id
LIMIT 10;

-- name: ListItemsByLowerNameOfAPage :many
-- the sort sees one page the index walk produced under its LIMIT, never the company's rows
SELECT p.id FROM (
    SELECT id, name FROM pgtest_sortgate.items
    WHERE tenant_id = sqlc.arg(tenant_id)
    ORDER BY name, id
    LIMIT 20) p
ORDER BY lower(p.name), p.id
LIMIT 10;

-- name: ListItemsThatFailWhenRun :many
-- plans fine and fails when run (division by zero), so only a run reaches the error
SELECT id FROM pgtest_sortgate.items
WHERE tenant_id = sqlc.arg(tenant_id)
  AND 1 / (length(name) - length(name)) > 0
ORDER BY name, id
LIMIT 10;
