-- name: ListMembersForRanking :many
-- The members of ONE tenant a rank is read for (the sales targets grid): who they are, their
-- status and manager. tenant_id is bound explicitly on top of RLS. The rank is NOT computed here:
-- the adapter hands each member's live roles to authority.RankOf, the one rule (ADR 0069).
SELECT m.id, m.person_id, p.first_name, p.last_name, m.status, m.reports_to
FROM   identity.tenant_memberships m
JOIN   identity.persons p ON p.id = m.person_id
WHERE  m.tenant_id = sqlc.arg(tenant_id)::uuid
  AND  (sqlc.arg(all_members)::boolean OR m.id = ANY(sqlc.arg(ids)::uuid[]))
ORDER  BY m.id;

-- name: ListRolesOfMembers :many
-- The roles (live or not: the rank rule skips an inactive one) assigned to each of the members of
-- ONE tenant among ids.
SELECT ra.membership_id, r.id AS role_id, r.name, r.is_system_default, r.is_super_admin,
       r.hierarchy_level, r.is_active
FROM   identity.role_assignments ra
JOIN   identity.roles r ON r.id = ra.role_id AND r.tenant_id = ra.tenant_id
WHERE  ra.tenant_id = sqlc.arg(tenant_id)::uuid
  AND  ra.membership_id = ANY(sqlc.arg(member_ids)::uuid[])
ORDER  BY ra.membership_id, r.id;
