-- name: ListAllMembersForRanking :many
-- Every member of ONE tenant a rank is read for (the sales targets grid of the whole company): who
-- they are, their status and manager; the company's members by idx_memberships_tenant. tenant_id is
-- bound explicitly on top of RLS. The rank is NOT computed here: the adapter hands each member's
-- live roles to authority.RankOf, the one rule (ADR 0069).
SELECT m.id, m.person_id, p.first_name, p.last_name, m.status, m.reports_to, m.joined_at, m.left_at, m.joined_on
FROM   identity.tenant_memberships m
JOIN   identity.persons p ON p.id = m.person_id
WHERE  m.tenant_id = sqlc.arg(tenant_id)::uuid
ORDER  BY m.id;

-- name: ListMembersForRanking :many
-- The members of ONE tenant among ids a rank is read for, as ListAllMembersForRanking: one probe of
-- the key per asked id (`LIMIT 1`, exact: id is the key), the company checked outside it. One
-- statement for both, `all_members OR id = ANY(ids)`, could not probe the ids under a generic plan:
-- it read the company's members (idx_memberships_tenant) beside a long tail of small companies
-- (lane ST), so the whole company is a statement of its own.
SELECT m.id, m.person_id, p.first_name, p.last_name, m.status, m.reports_to, m.joined_at, m.left_at, m.joined_on
FROM   (SELECT DISTINCT unnest(sqlc.arg(ids)::uuid[]) AS id) x
CROSS  JOIN LATERAL (SELECT y.id, y.tenant_id, y.person_id, y.status, y.reports_to, y.joined_at, y.left_at, y.joined_on
                     FROM   identity.tenant_memberships y
                     WHERE  y.id = x.id
                     LIMIT  1) m
JOIN   identity.persons p ON p.id = m.person_id
WHERE  m.tenant_id = sqlc.arg(tenant_id)::uuid
ORDER  BY m.id;

-- name: ListRolesOfMembers :many
-- The roles (live or not: the rank rule skips an inactive one) assigned to each of the members of
-- ONE tenant among ids: each member's assignments by the primary key (membership_id, role_id), each
-- role by a probe of its key alone (`LIMIT 1`, exact), the company checked on the role (an
-- assignment's tenant is its role's, fk_role_assignments_role_same_tenant). Written with
-- `ra.tenant_id = $1 AND ra.membership_id = ANY($2)`, the plans read the company's assignments
-- (idx_role_assignments_tenant, generic) or the role's holders (idx_role_assignments_role, custom)
-- beside a long tail of small companies (lane ST).
SELECT ra.membership_id, r.id AS role_id, r.name, r.is_system_default, r.is_super_admin,
       r.hierarchy_level, r.is_active, r.permissions
FROM   (SELECT DISTINCT unnest(sqlc.arg(member_ids)::uuid[]) AS id) x
JOIN   identity.role_assignments ra ON ra.membership_id = x.id
CROSS  JOIN LATERAL (SELECT y.id, y.tenant_id, y.name, y.is_system_default, y.is_super_admin,
                            y.hierarchy_level, y.is_active, y.permissions
                     FROM   identity.roles y
                     WHERE  y.id = ra.role_id
                     LIMIT  1) r
WHERE  r.tenant_id = sqlc.arg(tenant_id)::uuid
ORDER  BY ra.membership_id, r.id;
