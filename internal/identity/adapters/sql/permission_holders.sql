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

-- name: ListActiveHoldersWithRank :many
-- The approvals notification (design 2026-11-29): the active members holding any of the permissions
-- through a role (the caller passes the approving permission and tenant.admin, which implies it),
-- each with their rank, so the composition root can pick the nearest member above a
-- requester who may decide their request. A rank is authority.RankOf, as the permission-request
-- decide box computes it: the most senior effective level among the member's LIVE roles, 99 with
-- none; a level-0 role other than the Company Owner system role counts as the user tier, 50. The
-- holders come from the company's assignments of the holding roles (the plan gate pins it); the
-- rank is one probe of the holder's own assignments.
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
    SELECT DISTINCT m.id
    FROM   identity.tenant_memberships m
    JOIN   identity.role_assignments ra
        ON ra.membership_id = m.id
       AND ra.tenant_id     = m.tenant_id
    JOIN   identity.roles r
        ON r.id        = ra.role_id
       AND r.tenant_id = ra.tenant_id
       AND r.is_active
    WHERE  m.tenant_id = sqlc.arg('tenant_id')
    AND    m.status    = 'active'
    AND    (r.is_super_admin OR jsonb_exists_any(r.permissions, sqlc.arg('permissions')::text[]))
) h
ORDER  BY h.id;
