-- Identity module — the reads behind the Home summary (web contract A-1). Read-only,
-- tenant-scoped by RLS and by the tenant_id predicate. The pending approvals are not here:
-- the Home reads the caller's approver queue itself (review RG1-I2), the decider rules
-- included, through the composition root.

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
