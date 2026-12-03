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

-- name: ListActiveHoldersWithRank :many
-- The approvals notification (design 2026-11-29): the active members who EFFECTIVELY hold any of
-- the permissions (the caller passes the approving permission and tenant.admin, which implies it),
-- each with their rank, so the composition root can pick the nearest member above a requester who
-- may decide their request. "Effectively" is the rule the decide route reads from the token
-- (Membership.EffectivePermissions, authn.Satisfies): a permission held through a live role or an
-- unexpired 'granted' override, unless a 'revoked' override of that same permission removes it; a
-- super-admin role holds everything and a revoke does not remove it. So a member who may decide
-- only through a (time-bound) grant is a holder, and a role holder whose approving permission is
-- revoked is not (unless they still hold tenant.admin, which implies it).
-- A rank is authority.RankOf, as the permission-request decide box computes it: the most senior
-- effective level among the member's LIVE roles, 99 with none; a level-0 role other than the
-- Company Owner system role counts as the user tier, 50. The holders come from the company's
-- assignments of the holding roles and the company's granted overrides (the plan gate pins it);
-- each revoke is one primary-key probe; the rank is one probe of the holder's own assignments.
SELECT h.id,
       COALESCE((
           SELECT min(CASE WHEN r2.hierarchy_level = 0
                            AND NOT (r2.is_system_default AND NOT r2.is_super_admin AND r2.name = 'Company Owner')
                           THEN 50 ELSE r2.hierarchy_level END)
           FROM   identity.role_assignments ra2
           JOIN   identity.roles r2 ON r2.id = ra2.role_id AND r2.tenant_id = ra2.tenant_id
           WHERE  ra2.membership_id = h.id
             AND  ra2.tenant_id     = sqlc.arg('tenant_id')
             AND  r2.is_active), 99)::int AS rank
FROM (
    -- Through a role: the company's live roles that are super-admin or grant one of the
    -- permissions, then their assignments. A role grant counts unless a revoke of that same
    -- permission removes it. The revoke and the member's status are each a scalar probe of a unique
    -- key per candidate, never flattened into a join over the company's members or overrides.
    SELECT ra.membership_id AS id
    FROM   identity.roles r
    JOIN   identity.role_assignments ra
        ON ra.role_id   = r.id
       AND ra.tenant_id = r.tenant_id
    WHERE  r.tenant_id = sqlc.arg('tenant_id')
    AND    r.is_active
    AND    (r.is_super_admin OR jsonb_exists_any(r.permissions, sqlc.arg('permissions')::text[]))
    AND    (SELECT m.status FROM identity.tenant_memberships m WHERE m.id = ra.membership_id) = 'active'
    AND    (r.is_super_admin
            OR EXISTS (
                SELECT 1
                FROM   unnest(sqlc.arg('permissions')::text[]) AS p(name)
                WHERE  jsonb_exists(r.permissions, p.name)
                AND    (SELECT rv.kind
                        FROM   identity.membership_permission_overrides rv
                        WHERE  rv.membership_id   = ra.membership_id
                        AND    rv.permission_name = p.name) IS DISTINCT FROM 'revoked'))
    UNION
    -- Through an unexpired grant (one row per member and permission, so a grant is never also a
    -- revoke), from the company's grants of the permissions (idx_perm_overrides_granted); the
    -- member is active, one scalar probe of their own row.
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
