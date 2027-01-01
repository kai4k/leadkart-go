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
-- The approvals notification (design 2026-11-29): the active members who MAY effectively hold one of
-- the permissions (the caller passes the approving permission and tenant.admin, which implies it),
-- through a live role that grants one or is super-admin, or through an unexpired 'granted' override.
-- Who holds one after the revokes, and with what rank, is the domain's rule, applied in Go
-- (Membership.EffectivePermissions, authority.RankOf). The candidates come from the company's
-- assignments of the holding roles and the company's granted overrides (the plan gate pins it).
SELECT h.id::uuid AS id
FROM (
    -- Through a role: the company's live roles that are super-admin or grant one of the
    -- permissions, then their assignments. The member's status is a scalar probe of the key per
    -- candidate, never flattened into a join over the company's members.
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
    -- Through an unexpired grant, from the company's grants of the permissions
    -- (idx_perm_overrides_granted); the member is active, one scalar probe of their own row.
    SELECT o.membership_id AS id
    FROM   unnest(sqlc.arg('permissions')::text[]) AS gp(name)
    JOIN   identity.membership_permission_overrides o
        ON o.tenant_id       = sqlc.arg('tenant_id')
       AND o.permission_name = gp.name
       AND o.kind            = 'granted'
    WHERE  (o.expires_at IS NULL OR o.expires_at > sqlc.arg('now')::timestamptz)
    AND    (SELECT gm.status FROM identity.tenant_memberships gm WHERE gm.id = o.membership_id) = 'active'
) h
ORDER  BY h.id;
