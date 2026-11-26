-- Identity module — the reads behind the Home summary (web contract A-1). Read-only,
-- tenant-scoped by RLS and by the tenant_id predicate.

-- name: HomePendingApprovals :many
-- The permission requests waiting for a decision, leaving out the caller's own (nobody
-- decides their own): how many in all and the longest-waiting few, oldest first, each with
-- the requester's name. idx_permission_requests_tenant_pending holds only the pending rows
-- (few), read backwards for oldest-first.
SELECT r.id, r.created_at, p.first_name, p.last_name,
       (count(*) OVER ())::bigint AS total
FROM   identity.permission_requests r
JOIN   identity.tenant_memberships m ON m.id = r.requester_membership_id AND m.tenant_id = r.tenant_id
JOIN   identity.persons p ON p.id = m.person_id
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.state = 'pending'
AND    r.requester_membership_id <> sqlc.arg('caller')::uuid
ORDER  BY r.created_at, r.id
LIMIT  sqlc.arg('row_limit');

-- name: HomeMemberNames :many
-- The name and person of the given members of the company, any status (a leaver's name
-- still resolves): a primary-key probe per id.
SELECT m.id AS membership_id, m.person_id, p.first_name, p.last_name
FROM   identity.tenant_memberships m
JOIN   identity.persons p ON p.id = m.person_id
WHERE  m.tenant_id = sqlc.arg('tenant_id')::uuid
AND    m.id = ANY(sqlc.arg('ids')::uuid[]);

-- name: HomeActiveMembers :one
-- How many active members the company has (the team station's count).
SELECT (count(*))::bigint AS active
FROM   identity.tenant_memberships
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
AND    status = 'active';
