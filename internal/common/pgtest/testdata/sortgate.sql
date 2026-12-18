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

-- name: ListItemsByLowerNamePrefix :many
-- A few rows of one company (names are hex: a one-character prefix matches about thirty of 500), sorted by an expression: the
-- range is small on this seed, and no LIMIT bounds it (measured rule passes, LIMIT rule must not).
SELECT id FROM pgtest_sortgate.items
WHERE tenant_id = sqlc.arg(tenant_id)
  AND name >= sqlc.arg(from_name)::text AND name < sqlc.arg(to_name)::text
ORDER BY lower(name), id
LIMIT 10;

-- name: ListItemsByLowerNamePrefixOfACte :many
-- The same unbounded prefix range read in a materialized CTE the Sort reads through a CTE Scan: no table is read under the Sort
-- node itself, so only a gate that follows the CTE sees the missing LIMIT.
WITH c AS MATERIALIZED (
    SELECT id, name FROM pgtest_sortgate.items
    WHERE tenant_id = sqlc.arg(tenant_id)
      AND name >= sqlc.arg(from_name)::text AND name < sqlc.arg(to_name)::text)
SELECT id FROM c
ORDER BY lower(name), id
LIMIT 10;

-- name: ListItemsByNameKeysetAsFilter :many
-- The page walk of ListItemsByName whose keyset the planner cannot use as an Index Cond (IS TRUE hides it): it reads the company's
-- index from the start and drops rows, so only a gate that asks for the keyset in the Index Cond refuses it.
SELECT id FROM pgtest_sortgate.items
WHERE tenant_id = sqlc.arg(tenant_id)
  AND ((name, id) > (sqlc.arg(after_name)::text, sqlc.arg(after_id)::uuid)) IS TRUE
ORDER BY name, id
LIMIT sqlc.arg(page_limit);
