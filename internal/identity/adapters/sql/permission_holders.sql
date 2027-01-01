-- Who holds a permission in a company: the read the Notifications module needs to
-- address stock alerts (it cannot read the identity schema, so the composition
-- root binds a port to this query).

-- name: ListActiveMembershipsHoldingAnyPermission :many
-- Active memberships of the tenant holding at least one of the permissions through
-- a role (a super-admin role holds every permission). Direct per-member overrides
-- are not consulted: an alert is addressed to the role holders.
SELECT DISTINCT m.id
FROM   identity.tenant_memberships m
JOIN   identity.role_assignments ra
    ON ra.membership_id = m.id
   AND ra.tenant_id     = m.tenant_id
JOIN   identity.roles r
    ON r.id = ra.role_id
   AND r.is_active
WHERE  m.tenant_id = $1
AND    m.status    = 'active'
AND    (r.is_super_admin OR jsonb_exists_any(r.permissions, sqlc.arg(permissions)::text[]))
ORDER  BY m.id;

-- name: ListActiveSuperUsers :many
-- The active members of the tenant who hold a live super-admin role: the token's is_super_user
-- (permissions.Resolver.ResolveAuth). In LeadKart's own tenant only they decide a staff member's
-- sign-in, so the email-change notices go to them (ADR 0078, re-review RR-M3).
SELECT DISTINCT m.id
FROM   identity.tenant_memberships m
JOIN   identity.role_assignments ra
    ON ra.membership_id = m.id
   AND ra.tenant_id     = m.tenant_id
JOIN   identity.roles r
    ON r.id        = ra.role_id
   AND r.tenant_id = ra.tenant_id
   AND r.is_active
   AND r.is_super_admin
WHERE  m.tenant_id = $1
AND    m.status    = 'active'
ORDER  BY m.id;

-- name: ListActiveHolderCandidates :many
-- The active members who MAY hold any of the permissions: assigned a live role that is super-admin
-- or grants one, or given a 'granted' override of one. A superset: expiry, revokes and rank are the
-- domain's rules, applied to these members by query.RankHolders. The candidates come from the
-- company's assignments of the holding roles and the company's granted overrides (the plan gate
-- pins it); the member's status is a scalar probe of their own row, never a join over the company.
SELECT h.id
FROM (
    SELECT ra.membership_id AS id
    FROM   identity.roles r
    JOIN   identity.role_assignments ra
        ON ra.role_id   = r.id
       AND ra.tenant_id = r.tenant_id
    WHERE  r.tenant_id = sqlc.arg('tenant_id')
    AND    r.is_active
    AND    (r.is_super_admin OR jsonb_exists_any(r.permissions, sqlc.arg('permissions')::text[]))
    AND    (SELECT m.status FROM identity.tenant_memberships m WHERE m.id = ra.membership_id) = 'active'
    UNION
    SELECT o.membership_id AS id
    FROM   unnest(sqlc.arg('permissions')::text[]) AS gp(name)
    JOIN   identity.membership_permission_overrides o
        ON o.tenant_id       = sqlc.arg('tenant_id')
       AND o.permission_name = gp.name
       AND o.kind            = 'granted'
    WHERE  (SELECT gm.status FROM identity.tenant_memberships gm WHERE gm.id = o.membership_id) = 'active'
) h
ORDER  BY h.id;
