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

-- name: ListItemsByLowerNamePrefix :many
-- A few rows of one company (names are hex: a one-character prefix matches about thirty of 500), sorted by an expression.
SELECT id FROM pgtest_sortgate.items
WHERE tenant_id = sqlc.arg(tenant_id)
  AND name >= sqlc.arg(from_name)::text AND name < sqlc.arg(to_name)::text
ORDER BY lower(name), id
LIMIT 10;
