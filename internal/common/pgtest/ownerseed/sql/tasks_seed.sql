-- Test-only seeds and reads of tasks.work_items, run as the schema owner.

-- name: SeedWalkTasks :exec
-- One company's work items (the seed and its ordinal name it): n tasks over the given assignees and leads, 10 assigners, times repeating so every order has ties.
INSERT INTO tasks.work_items
    (id, tenant_id, type, priority, state, title, assigned_to_membership_id, assigned_by_membership_id, due_at, created_at,
     created_by_membership_id, lead_id, batch_id)
SELECT md5(sqlc.arg(seed)::text || 'w' || sqlc.arg(company)::int || '-' || g)::uuid, md5(sqlc.arg(seed)::text || sqlc.arg(company)::int)::uuid,
       CASE WHEN g % 3 = 0 THEN 'manual' ELSE 'follow_up' END,
       (ARRAY['low','medium','high','urgent'])[1 + g % 4],
       CASE WHEN g % 10 = 0 THEN 'pending' ELSE 'completed' END, 'Call',
       md5(sqlc.arg(seed)::text || 'a' || (g % sqlc.arg(assignees)::int))::uuid, md5(sqlc.arg(seed)::text || 'b' || (g % 10))::uuid,
       date_trunc('minute', now()) + ((g / 3) || ' minutes')::interval,
       date_trunc('minute', now()) - ((g / 5) || ' minutes')::interval,
       md5(sqlc.arg(seed)::text || 'b' || (g % 10))::uuid, md5(sqlc.arg(seed)::text || 'l' || (g % sqlc.arg(leads)::int))::uuid,
       CASE WHEN g % 97 = 0 THEN md5(sqlc.arg(seed)::text || 'batch')::uuid END
FROM generate_series(1, sqlc.arg(n)::int) g;

-- name: WorkItemsOfCompany :many
-- Every live work item of a company, unordered: the reference a test filters and orders in Go to check the repository's pages against.
SELECT id::text AS id, coalesce(assigned_to_membership_id::text, '')::text AS assigned_to, coalesce(assigned_by_membership_id::text, '')::text AS assigned_by, coalesce(lead_id::text, '')::text AS lead_id,
       coalesce(batch_id::text, '')::text AS batch_id, state, type, priority, priority_rank, due_at, created_at
FROM   tasks.work_items
WHERE  tenant_id = sqlc.arg(tenant_id)::text::uuid AND NOT is_deleted;
