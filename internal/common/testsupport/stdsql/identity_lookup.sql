-- Test-support reads and fixture writes for the bootstrap seed test (cmd/bootstrap/seedtest). database/sql flavoured
-- because cmd/bootstrap itself runs on a *sql.DB; ids travel as text. Never used by production code.

-- name: GetTenantBySlug :one
SELECT id::text AS id, slug, status, legal_name FROM identity.tenants WHERE slug = @slug;

-- name: CountTenantsBySlug :one
SELECT count(*) FROM identity.tenants WHERE slug = @slug;

-- name: GetSeededSuperAdminPerson :one
SELECT p.id::text AS id, p.email, COALESCE((
           SELECT l.password_hash
           FROM   identity.membership_logins l
           JOIN   identity.tenant_memberships m ON m.id = l.membership_id
           JOIN   identity.tenants t ON t.id = m.tenant_id AND t.slug = 'platform'
           WHERE  m.person_id = p.id), '')::text AS password_hash, p.first_name, p.last_name
FROM   identity.persons p WHERE p.email = @email;

-- name: GetActiveRoleByName :one
SELECT id::text AS id, name, is_super_admin, is_system_default
FROM   identity.roles
WHERE  tenant_id = @tenant_id::uuid AND name = @name AND is_active;

-- name: DeactivateRole :exec
UPDATE identity.roles SET is_active = false WHERE id = @id::uuid;

-- name: CountActiveSuperAdminRoles :one
SELECT count(*) FROM identity.roles WHERE is_super_admin AND is_active;

-- name: GetMembershipForPerson :one
SELECT id::text AS id, status FROM identity.tenant_memberships
WHERE  person_id = @person_id::uuid AND tenant_id = @tenant_id::uuid;

-- name: CountRoleAssignmentsForMembershipAndRole :one
SELECT count(*) FROM identity.role_assignments
WHERE  membership_id = @membership_id::uuid AND role_id = @role_id::uuid;

-- name: CountAllPersons :one
SELECT count(*) FROM identity.persons;

-- name: CountAllMemberships :one
SELECT count(*) FROM identity.tenant_memberships;

-- name: CountAllRoleAssignments :one
SELECT count(*) FROM identity.role_assignments;

-- name: GetRoleHierarchyLevel :one
SELECT hierarchy_level::int AS hierarchy_level FROM identity.roles WHERE id = @id::uuid;

-- name: InsertCompanyMemberPerson :exec
INSERT INTO identity.persons (id, email, first_name, last_name, is_active, created_at)
VALUES (@id::uuid, @email, 'Company', 'Member', true, now());

-- name: LeaveMembership :exec
UPDATE identity.tenant_memberships SET status = 'left', left_at = now() WHERE id = @id::uuid;

-- name: SuspendPerson :exec
UPDATE identity.persons SET is_globally_suspended = true WHERE id = @id::uuid;

-- name: DeactivatePerson :exec
UPDATE identity.persons SET is_active = false WHERE id = @id::uuid;

-- name: InsertPlatformTenant :exec
INSERT INTO identity.tenants (id, slug, legal_name, display_name, status, created_at, activated_at)
VALUES (@id::uuid, 'platform', 'LeadKart Platform', 'LeadKart', 'active', now(), now());

-- name: BackendPID :one
SELECT pg_backend_pid()::bigint AS pid;

-- name: FindPlatformSuperAdminIDs :one
SELECT p.id::text AS person_id, m.id::text AS membership_id, t.id::text AS tenant_id
FROM   identity.persons p
JOIN   identity.tenant_memberships m ON m.person_id = p.id
JOIN   identity.tenants t ON t.id = m.tenant_id AND t.slug = 'platform'
WHERE  p.email = @email;

-- name: ListAuditRowsByAction :many
SELECT coalesce(user_id::text, '')::text AS user_id, coalesce(tenant_id::text, '')::text AS tenant_id, succeeded, payload::text AS payload
FROM   common.audit_log_entry
WHERE  action = @action;
