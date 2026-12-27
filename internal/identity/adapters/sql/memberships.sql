-- Membership queries — identity.tenant_memberships is RLS+FORCE.
-- Reads through this query path see only the current tenant's rows
-- unless app.is_platform=true. Cross-tenant login resolution goes
-- through GetPersonAndActiveMembershipsByEmail (in persons.sql) under
-- TxScopePlatform — one roundtrip JOIN over the partial index
-- idx_memberships_person_active. A person may be Active in several
-- tenants (ADR 0079); uq_memberships_person_tenant keeps one membership
-- per person per tenant.

-- name: InsertMembership :exec
-- created_by_membership_id is the audit chain — who invited this
-- user. NULL for self-bootstrapped paths (RegisterTenant first
-- admin, SuperAdmin via cmd/bootstrap). Composite FK to
-- (id, tenant_id) prevents cross-tenant audit-chain spoofing per
-- migration 20260507000008. mobile is the member's optional mobile (NULL for none);
-- uq_memberships_tenant_mobile refuses one a current member of the tenant holds.
INSERT INTO identity.tenant_memberships (
    id, person_id, tenant_id, status, joined_at, created_by_membership_id, import_id, mobile, mobile_set_by_admin
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: InsertMemberships :exec
-- The bulk import's memberships (plan 2026-12-07): one multi-row statement for a chunk of ONE
-- tenant. INSERT ... SELECT FROM unnest, never COPY: COPY FROM is refused on a table with
-- row-level security, and tenant_memberships has FORCE RLS. reports_to and
-- created_by_membership_id are NULL where the array holds NULL; the composite foreign keys
-- check each against the same tenant. A manager created in the same chunk is a row of this
-- statement: foreign keys are checked at the end of the statement, so the order of the rows
-- does not matter. uq_memberships_person_tenant refuses a person already in the tenant, and
-- uq_memberships_tenant_mobile a mobile a current member holds; '' in mobiles is no mobile (NULL).
INSERT INTO identity.tenant_memberships (
    id, person_id, tenant_id, status, joined_at, created_by_membership_id, import_id,
    reports_to, mobile, mobile_set_by_admin
)
SELECT u.id, u.person_id, sqlc.arg(tenant_id)::uuid, u.status, u.joined_at, u.created_by, u.import_id,
       u.reports_to, NULLIF(u.mobile, ''), u.mobile_set_by_admin
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(person_ids)::uuid[]) AS person_id,
               unnest(sqlc.arg(statuses)::text[]) AS status,
               unnest(sqlc.arg(joined_ats)::timestamptz[]) AS joined_at,
               unnest(sqlc.arg(created_bys)::uuid[]) AS created_by,
               unnest(sqlc.arg(import_ids)::uuid[]) AS import_id,
               unnest(sqlc.arg(reports_tos)::uuid[]) AS reports_to,
               unnest(sqlc.arg(mobiles)::text[]) AS mobile,
               unnest(sqlc.arg(mobile_set_by_admins)::boolean[]) AS mobile_set_by_admin) AS u;

-- name: GetMembershipByID :one
SELECT id, person_id, tenant_id, status, joined_at, left_at,
       designation, department, status_message, reports_to,
       created_by_membership_id, import_id, mobile, mobile_set_by_admin, joined_on, employment_type
FROM   identity.tenant_memberships
WHERE  id = $1;

-- name: GetSessionTarget :one
-- The login's in-transaction re-check (fix round 13, item 8): the status, owner and
-- tenant of the membership a session is about to be opened for, and that tenant's
-- status, as they are NOW. A plain read - no FOR clause - so it takes no row lock and
-- adds no edge to the lock order (authority commands: tenant advisory -> membership
-- -> person; the login holds person (share) when it reads this).
SELECT m.person_id, m.tenant_id, m.status AS membership_status, t.status AS tenant_status
FROM   identity.tenant_memberships m
JOIN   identity.tenants t ON t.id = m.tenant_id
WHERE  m.id = $1;

-- name: ListMembershipsByIDs :many
-- A batch read of memberships by id (RLS scopes them to the transaction's
-- tenant); an id with no row is simply absent. Powers the approver queue, which
-- projects each distinct requester once.
-- One probe of the key per asked id (`m.id = x.id LIMIT 1`, exact: id is the key): as `id = ANY($1)`
-- the plans read the key as a bitmap of the whole list (lane ST: every list-of-ids read probes each id).
SELECT m.id, m.person_id, m.tenant_id, m.status, m.joined_at, m.left_at,
       m.designation, m.department, m.status_message, m.reports_to,
       m.created_by_membership_id, m.import_id, m.mobile, m.mobile_set_by_admin, m.joined_on, m.employment_type
FROM   (SELECT DISTINCT unnest($1::uuid[]) AS id) x
CROSS  JOIN LATERAL (SELECT y.id, y.person_id, y.tenant_id, y.status, y.joined_at, y.left_at,
                            y.designation, y.department, y.status_message, y.reports_to,
                            y.created_by_membership_id, y.import_id, y.mobile, y.mobile_set_by_admin, y.joined_on, y.employment_type
                     FROM   identity.tenant_memberships y
                     WHERE  y.id = x.id
                     LIMIT  1) m
ORDER  BY m.joined_at, m.id;

-- name: GetMembershipByIDForUpdate :one
-- The aggregate-writer load (UpdateByID): takes the row lock so every writer of a
-- membership serialises on it and persists a snapshot read after the previous
-- writer committed (hierarchy round 4, I1). FOR NO KEY UPDATE, not FOR UPDATE:
-- it conflicts with itself and every other writer but not with the FOR KEY SHARE
-- a foreign-key check takes (role_assignments, reports_to, created_by inserts), so
-- unrelated inserts referencing the row are never blocked and cannot deadlock.
SELECT id, person_id, tenant_id, status, joined_at, left_at,
       designation, department, status_message, reports_to,
       created_by_membership_id, import_id, mobile, mobile_set_by_admin, joined_on, employment_type
FROM   identity.tenant_memberships
WHERE  id = $1
FOR NO KEY UPDATE;

-- name: GetActiveMembershipByPersonAndTenant :one
SELECT id, person_id, tenant_id, status, joined_at, left_at,
       designation, department, status_message, reports_to,
       created_by_membership_id, import_id, mobile, mobile_set_by_admin, joined_on, employment_type
FROM   identity.tenant_memberships
WHERE  person_id = $1
  AND  tenant_id = $2
  AND  status    = 'active';

-- name: ListMembershipsForPerson :many
-- Cross-tenant list of a Person's memberships. RLS filters to current
-- tenant unless platform-bypass is set; cross-tenant enumeration runs
-- under platform context (global-suspend cascade flows).
SELECT id, person_id, tenant_id, status, joined_at, left_at,
       designation, department, status_message, reports_to,
       created_by_membership_id, import_id, mobile, mobile_set_by_admin, joined_on, employment_type
FROM   identity.tenant_memberships
WHERE  person_id = $1
ORDER  BY joined_at;

-- name: ListActiveMembershipsForPerson :many
-- Every ACTIVE membership of a Person across tenants, ordered by tenant (ADR
-- 0079: a person may be Active in several). Platform scope.
SELECT id, person_id, tenant_id, status, joined_at, left_at,
       designation, department, status_message, reports_to,
       created_by_membership_id, import_id, mobile, mobile_set_by_admin, joined_on, employment_type
FROM   identity.tenant_memberships
WHERE  person_id = $1
  AND  status    = 'active'
ORDER  BY tenant_id;

-- name: ListSignInCompaniesForPerson :many
-- The companies a Person may be offered at sign-in or switch to (ADR 0079): every ACTIVE
-- membership with its company's slug, display name and status and its login's stamp (NULL: no
-- login), ordered like GetPersonAndActiveMembershipsByEmail. The company choice and the switch
-- offer only the memberships the sign-in proved, while their stamps are unchanged (ADR 0079
-- amendment). Platform scope.
SELECT m.id             AS membership_id,
       m.tenant_id,
       t.slug           AS tenant_slug,
       t.display_name   AS tenant_display_name,
       t.status         AS tenant_status,
       l.security_stamp AS login_stamp
FROM   identity.tenant_memberships m
JOIN   identity.tenants t ON t.id = m.tenant_id
LEFT   JOIN identity.membership_logins l ON l.membership_id = m.id
WHERE  m.person_id = $1
  AND  m.status    = 'active'
ORDER  BY lower(t.display_name), m.id;

-- name: ListCurrentMembershipRefsForPerson :many
-- The person's CURRENT (active or inactive) memberships in every tenant: id,
-- tenant and status. Run by MembershipRepository.ListCurrentRefsForPersonInTx
-- inside a savepoint that sets the platform scope and is rolled back, on the
-- caller's transaction: the person change guard's re-read under the tenant
-- authority lock and the person row, and the join's re-check of an existing
-- person under the same locks.
SELECT id, tenant_id, status
FROM   identity.tenant_memberships
WHERE  person_id = $1
  AND  status IN ('active', 'inactive')
ORDER  BY tenant_id;

-- name: ListMembershipsInCurrentTenant :many
-- One company's members. The tenant is filtered here and not left to RLS: the
-- person guard reads it inside a platform-scope transaction.
SELECT id, person_id, tenant_id, status, joined_at, left_at,
       designation, department, status_message, reports_to,
       created_by_membership_id, import_id, mobile, mobile_set_by_admin, joined_on, employment_type
FROM   identity.tenant_memberships
WHERE  tenant_id = $1
ORDER  BY joined_at;

-- name: ListActiveMembershipsInTenantPage :many
-- Keyset-paginated active-only listing per ADR 0038. Backed by the
-- partial composite index idx_memberships_tenant_active_joined
-- (tenant_id, joined_at DESC, id DESC) WHERE status = 'active' —
-- planner emits Index Scan, not Seq Scan + Filter, when the cursor
-- predicate uses tuple-comparison.
--
-- Cursor semantics: (sqlc.arg(before_joined_at), sqlc.arg(before_id))
-- is the previous-page boundary. First page passes the sentinel
-- (now() + 1 day, '00000000-0000-0000-0000-000000000000') so the
-- tuple comparison admits every row.
--
-- LIMIT is page_size+1 (the "peek one extra" trick from ADR 0038);
-- the caller drops the extra row when present + uses it to set
-- next_cursor.
--
-- The company is named in the statement (tenant_id = $n) as well as by row-level security: the
-- security qual is an OR with the platform flag, which the planner cannot use to pick the
-- company's index, so without the explicit predicate it walked whichever index was narrowest.
--
-- Status filter is hard-coded to 'active' to match the partial index;
-- inactive listing path (?status=inactive) lands as a separate query
-- when frontend asks.
SELECT id, person_id, tenant_id, status, joined_at, left_at,
       designation, department, status_message, reports_to,
       created_by_membership_id, import_id, mobile, mobile_set_by_admin, joined_on, employment_type
FROM   identity.tenant_memberships
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  status = 'active'
  AND  (joined_at, id) < (sqlc.arg('before_joined_at')::timestamptz, sqlc.arg('before_id')::uuid)
ORDER  BY joined_at DESC, id DESC
LIMIT  sqlc.arg('limit');

-- name: ListMembershipsLinkedTo :many
-- The reporting neighbours of a set of memberships (RLS scopes them to the
-- transaction tenant): their direct managers and their direct reports, never
-- the members themselves. Powers the re-level reporting rule, which must look at
-- the holders lines and nothing else. reports_to has idx_memberships_reports_to;
-- the manager side is a primary-key lookup per listed member.
SELECT m.id, m.person_id, m.tenant_id, m.status, m.joined_at, m.left_at,
       m.designation, m.department, m.status_message, m.reports_to,
       m.created_by_membership_id, m.import_id, m.mobile, m.mobile_set_by_admin, m.joined_on, m.employment_type
FROM   identity.tenant_memberships m
WHERE  NOT (m.id = ANY($1::uuid[]))
  AND  (m.reports_to = ANY($1::uuid[])
        OR m.id IN (SELECT s.reports_to FROM identity.tenant_memberships s
                    WHERE s.id = ANY($1::uuid[]) AND s.reports_to IS NOT NULL))
ORDER  BY m.joined_at, m.id;

-- name: ListMembershipsReportingTo :many
-- The direct reports of one membership, any status (RLS scopes them to the transaction
-- tenant). Powers the leaver's reports transfer (ADR 0076 L8). idx_memberships_reports_to.
SELECT m.id, m.person_id, m.tenant_id, m.status, m.joined_at, m.left_at,
       m.designation, m.department, m.status_message, m.reports_to,
       m.created_by_membership_id, m.import_id, m.mobile, m.mobile_set_by_admin, m.joined_on, m.employment_type
FROM   identity.tenant_memberships m
WHERE  m.reports_to = $1::uuid
ORDER  BY m.joined_at, m.id;

-- name: GetMembershipSubtreeHeight :one
-- How many levels sit under one membership in the reporting tree, any status (ADR 0076 H8).
-- CYCLE stops a loop written by raw SQL; the depth predicate caps the walk at $2 levels.
WITH RECURSIVE tree AS (
    SELECT m.id, 0 AS depth
    FROM   identity.tenant_memberships m
    WHERE  m.id = $1::uuid
  UNION ALL
    SELECT c.id, t.depth + 1
    FROM   identity.tenant_memberships c
    JOIN   tree t ON c.reports_to = t.id
    WHERE  t.depth < $2::int
) CYCLE id SET is_cycle USING path
SELECT COALESCE(MAX(depth) FILTER (WHERE NOT is_cycle), 0)::int AS height
FROM   tree;

-- name: GetMembershipDepths :many
-- How many members sit above each of the given memberships of the tenant in the reporting tree,
-- any status, in one statement (the bulk import reads every existing manager of a chunk at once,
-- ADR 0076 H8). The walk climbs reports_to and stops one level past the cap, so a chain deeper
-- than the cap, or a loop written by raw SQL, answers cap + 1 and the caller refuses it. A
-- reports_to naming no member of the tenant ends the walk. tenant_id is bound explicitly on top
-- of RLS.
-- Each asked member and each manager on the way up is one probe of the key alone (`LIMIT 1`, exact:
-- id is the key), the company checked outside it: written as `tenant_id = $1 AND id = ANY($2)` and
-- joined on `p.tenant_id = $1`, a generic plan priced the company at 1 / n_distinct(tenant_id) (about
-- one member beside a long tail of small companies) and read the company's members
-- (idx_memberships_tenant) for the start and at every level (lane ST).
WITH RECURSIVE up AS (
    SELECT m.id AS start_id, m.reports_to AS above, 0 AS depth
    FROM   (SELECT DISTINCT unnest(sqlc.arg(ids)::uuid[]) AS id) x
    CROSS  JOIN LATERAL (SELECT y.id, y.tenant_id, y.reports_to
                         FROM   identity.tenant_memberships y
                         WHERE  y.id = x.id
                         LIMIT  1) m
    WHERE  m.tenant_id = sqlc.arg(tenant_id)::uuid
  UNION ALL
    SELECT u.start_id, p.reports_to, u.depth + 1
    FROM   up u
    CROSS  JOIN LATERAL (SELECT y.tenant_id, y.reports_to
                         FROM   identity.tenant_memberships y
                         WHERE  y.id = u.above
                         LIMIT  1) p
    WHERE  u.depth <= sqlc.arg(max_depth)::int AND p.tenant_id = sqlc.arg(tenant_id)::uuid
)
SELECT start_id::uuid AS membership_id, MAX(depth)::int AS depth
FROM   up
GROUP  BY start_id;

-- name: ListMembershipsHoldingRole :many
-- Every membership of the current tenant (active or not) that holds the role.
-- Powers the role-in-use rule of DeleteRole (ADR 0069 A5). The role id is
-- the junction PK prefix, so this is an index range scan.
SELECT m.id, m.person_id, m.tenant_id, m.status, m.joined_at, m.left_at,
       m.designation, m.department, m.status_message, m.reports_to,
       m.created_by_membership_id, m.import_id, m.mobile, m.mobile_set_by_admin, m.joined_on, m.employment_type
FROM   identity.tenant_memberships m
JOIN   identity.role_assignments   ra ON ra.membership_id = m.id
WHERE  ra.role_id = $1
ORDER  BY m.joined_at, m.id;

-- name: ListSuperAdminMembershipsInTenant :many
-- Returns the active Memberships in the supplied tenant that hold a
-- role flagged is_super_admin=true. Powers the platform-tenant
-- deletion guard (cmd 20260507000008): a tenant containing any
-- SuperAdmin role-holder cannot be soft-deleted via the standard
-- tenant lifecycle commands. Queryable in O(1) via the partial index
-- idx_roles_super_admin.
SELECT m.id, m.person_id, m.tenant_id, m.status, m.joined_at,
       m.left_at, m.designation, m.department, m.status_message,
       m.reports_to, m.created_by_membership_id, m.import_id, m.mobile, m.mobile_set_by_admin, m.joined_on, m.employment_type
FROM   identity.tenant_memberships m
JOIN   identity.role_assignments  ra ON ra.membership_id = m.id
JOIN   identity.roles             r  ON r.id = ra.role_id
WHERE  m.tenant_id     = $1
  AND  m.status        = 'active'
  AND  r.is_super_admin = true
  AND  r.is_active;

-- name: UpdateMembershipStatus :exec
UPDATE identity.tenant_memberships
SET    status  = $2,
       left_at = $3
WHERE  id = $1;

-- name: UpdateMembershipPerson :exec
-- An email change moves the membership to the person holding the new address (ADR 0079
-- amendment, goal 5). uq_memberships_person_tenant refuses a person already in the tenant.
UPDATE identity.tenant_memberships
SET    person_id = $2
WHERE  id = $1;

-- name: UpdateMembershipProfile :exec
-- Per-tenant profile fields. designation/department/status_message default
-- to '' (NOT NULL DEFAULT ''); reports_to is NULLable (top-of-tree). Caller
-- (UpdateByID) writes the aggregate's current state — no per-field diff.
-- mobile is NULL for none; uq_memberships_tenant_mobile refuses one another
-- current member of the tenant holds. mobile_set_by_admin: an admin set or endorsed it
-- (chk_memberships_mobile_set_by_admin: never without a number).
UPDATE identity.tenant_memberships
SET    designation    = $2,
       department     = $3,
       status_message = $4,
       reports_to     = $5,
       mobile         = $6,
       mobile_set_by_admin = $7,
    joined_on       = $8,
    employment_type = $9
WHERE  id = $1;

-- name: InsertRoleAssignment :exec
-- Junction row. Caller MUST guarantee role.tenant_id == membership.tenant_id;
-- the composite FK on (membership_id, tenant_id) → tenant_memberships(id, tenant_id)
-- enforces this at the schema level.
INSERT INTO identity.role_assignments (
    membership_id, role_id, tenant_id, assigned_at
) VALUES ($1, $2, $3, $4);

-- name: InsertRoleAssignments :exec
-- The role assignments of a bulk import's chunk, one multi-row statement (one row per member
-- and role; ONE tenant). The composite foreign key checks each role and member against it.
INSERT INTO identity.role_assignments (membership_id, role_id, tenant_id, assigned_at)
SELECT u.membership_id, u.role_id, sqlc.arg(tenant_id)::uuid, sqlc.arg(assigned_at)::timestamptz
FROM   (SELECT unnest(sqlc.arg(membership_ids)::uuid[]) AS membership_id,
               unnest(sqlc.arg(role_ids)::uuid[]) AS role_id) AS u;

-- name: DeleteRoleAssignmentsByMembership :exec
-- Full clear. UpdateByID's persist step uses this + per-role InsertRoleAssignment
-- to project the aggregate's current RoleAssignments slice (replace-all
-- semantics — simpler than per-row diff tracking, idempotent).
DELETE FROM identity.role_assignments
WHERE  membership_id = $1;

-- name: ListRoleAssignmentsByMembership :many
SELECT membership_id, role_id, tenant_id, assigned_at
FROM   identity.role_assignments
WHERE  membership_id = $1
ORDER  BY assigned_at, role_id;

-- name: ListRoleAssignmentsByMemberships :many
-- The role assignments of many memberships in one statement: a list hydrates every row's roles at
-- once, never one read per row. Grouped by membership, then as ListRoleAssignmentsByMembership.
-- Each asked membership is one range of the primary key (membership_id, role_id) (lane ST: every
-- list-of-ids read probes each id; as `membership_id = ANY($1)` the plans read the key as a bitmap of
-- the whole list).
SELECT ra.membership_id, ra.role_id, ra.tenant_id, ra.assigned_at
FROM   (SELECT DISTINCT unnest(sqlc.arg(ids)::uuid[]) AS id) x
JOIN   identity.role_assignments ra ON ra.membership_id = x.id
ORDER  BY ra.membership_id, ra.assigned_at, ra.role_id;

-- name: InsertPermissionOverride :exec
-- Per-Membership permission overlay. kind ∈ {'granted', 'revoked'} —
-- the domain layer guarantees a permission_name appears at most once
-- per Membership (see Membership.GrantPermission / RevokePermission
-- auto-suppression).
--
-- expires_at NULL = perpetual (default). Set to a future timestamp by
-- the approval-workflow grant path per ADR 0055 — the resolver filters
-- expired entries at resolve time. Revoked-kind rows MUST pass NULL
-- (revocations are permanent until re-granted).
INSERT INTO identity.membership_permission_overrides (
    membership_id, permission_name, kind, tenant_id, updated_at, expires_at
) VALUES ($1, $2, $3, $4, $5, $6);

-- name: DeletePermissionOverridesByMembership :exec
DELETE FROM identity.membership_permission_overrides
WHERE  membership_id = $1;

-- name: ListPermissionOverridesByMembership :many
SELECT membership_id, permission_name, kind, tenant_id, updated_at, expires_at
FROM   identity.membership_permission_overrides
WHERE  membership_id = $1
ORDER  BY permission_name;

-- name: ListPermissionOverridesByMemberships :many
-- The permission overrides of many memberships in one statement (see
-- ListRoleAssignmentsByMemberships).
-- Each asked membership is one range of the primary key (membership_id, permission_name).
SELECT o.membership_id, o.permission_name, o.kind, o.tenant_id, o.updated_at, o.expires_at
FROM   (SELECT DISTINCT unnest(sqlc.arg(ids)::uuid[]) AS id) x
JOIN   identity.membership_permission_overrides o ON o.membership_id = x.id
ORDER  BY o.membership_id, o.permission_name;

-- name: SearchCurrentMembersByName :many
-- Member picker (lead reassignment): the members of the transaction tenant who are still with the
-- company (active or switched off; never one who left) whose display name contains the pattern.
-- Returns the membership id, the person's names, the designation and the member's status, never an
-- email or phone. The pattern is built by the caller with LIKE wildcards escaped (backslash is the
-- escape character). Persons who are inactive or globally suspended are not offered. tenant_id is
-- bound explicitly on top of RLS. A tenant's member set is small, so the match runs over the
-- (tenant_id) range of idx_memberships_tenant, with no trigram index of its own.
SELECT m.id AS membership_id, p.first_name, p.last_name, m.designation, m.status
FROM   identity.tenant_memberships m
JOIN   identity.persons p ON p.id = m.person_id
WHERE  m.tenant_id = sqlc.arg(tenant_id)::uuid
  AND  m.status <> 'left'
  AND  p.is_active
  AND  NOT p.is_globally_suspended
  AND  (p.first_name || ' ' || p.last_name) ILIKE sqlc.arg(pattern)::text
  -- ADR 0076 W5: bounded to the members the caller may assign to (their team, or themself).
  -- restricted false is the whole company; restricted true with no ids is nobody.
  AND  (NOT sqlc.arg(restricted)::bool OR m.id = ANY(sqlc.arg(within)::uuid[]))
ORDER  BY lower(p.first_name), lower(p.last_name), m.id
LIMIT  sqlc.arg('limit');

-- name: ListMemberNames :many
-- The names lookup of GET /users/names (ADR 0076 V11): the display-name parts and the status of
-- the members of ONE tenant among a set of ids, any status (a leaver's name resolves for good).
-- Nothing else is selected: no email, phone, person id, designation. tenant_id is bound
-- explicitly on top of RLS, so an id of another company is simply absent. A primary-key probe
-- per id.
-- The probe is of the key alone (`LIMIT 1`, exact: id is the key), the company checked outside it: as
-- `tenant_id = $1 AND id = ANY($2)` a generic plan priced the company at about one member beside a long
-- tail of small companies and read its members (idx_memberships_tenant) with the ids as a filter (lane ST).
SELECT m.id AS membership_id, m.status, p.first_name, p.last_name
FROM   (SELECT DISTINCT unnest(sqlc.arg(ids)::uuid[]) AS id) x
CROSS  JOIN LATERAL (SELECT y.id, y.tenant_id, y.status, y.person_id
                     FROM   identity.tenant_memberships y
                     WHERE  y.id = x.id
                     LIMIT  1) m
JOIN   identity.persons p ON p.id = m.person_id
WHERE  m.tenant_id = sqlc.arg(tenant_id)::uuid;

-- name: ListActorsInTenantByPersons :many
-- C4-2: names the people behind a page of audit rows, one read for the page: the member of ONE
-- tenant for each person asked, any status (a leaver still has a name). One membership per person
-- per tenant (uq_memberships_person_tenant), so a primary-key-sized probe per person. Nothing but
-- the display-name parts is selected.
SELECT m.id AS membership_id, m.person_id, p.first_name, p.last_name
FROM   identity.tenant_memberships m
JOIN   identity.persons p ON p.id = m.person_id
WHERE  m.tenant_id = sqlc.arg(tenant_id)::uuid
  AND  m.person_id = ANY(sqlc.arg(person_ids)::uuid[]);

-- name: ListMembershipsWithStatusInTenantPage :many
-- Keyset-paginated listing of ONE non-active status (the ?status=inactive and ?status=left forms of
-- the users list), same cursor contract as ListActiveMembershipsInTenantPage. A tenant's switched-off
-- or departed set is small, so it reads the (tenant_id) range of idx_memberships_tenant and sorts that.
SELECT id, person_id, tenant_id, status, joined_at, left_at,
       designation, department, status_message, reports_to,
       created_by_membership_id, import_id, mobile, mobile_set_by_admin, joined_on, employment_type
FROM   identity.tenant_memberships
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
  AND  status = sqlc.arg(status)::text
  AND  (joined_at, id) < (sqlc.arg(before_joined_at)::timestamptz, sqlc.arg(before_id)::uuid)
ORDER  BY joined_at DESC, id DESC
LIMIT  sqlc.arg('limit');

-- name: ListAllMembershipsInTenantPage :many
-- Keyset-paginated listing of every status (?status=all), same cursor contract.
SELECT id, person_id, tenant_id, status, joined_at, left_at,
       designation, department, status_message, reports_to,
       created_by_membership_id, import_id, mobile, mobile_set_by_admin, joined_on, employment_type
FROM   identity.tenant_memberships
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
  AND  (joined_at, id) < (sqlc.arg(before_joined_at)::timestamptz, sqlc.arg(before_id)::uuid)
ORDER  BY joined_at DESC, id DESC
LIMIT  sqlc.arg('limit');

-- name: ListMembershipsFilteredPage :many
-- The users list narrowed by direct reports, by manager state, by role (ADR 0076 5.1) and by the
-- bulk import that created the member (plan 2026-12-07), over
-- the status the caller asks for ('active', 'inactive', 'left' or 'all'); same keyset as the three
-- statements above unless sorted otherwise. Sorted by when added, by name or by joining date
-- (members with none last either way); a page resumes after the row `after_id`, whose sort key is
-- read again here so it is compared exactly as Postgres wrote it.
-- Every filter is optional (NULL / '' skip it). The manager and role tests are
-- EXISTS probes on primary-key and idx_role_assignments lookups; reports_to has
-- idx_memberships_reports_to.
SELECT m.id, m.person_id, m.tenant_id, m.status, m.joined_at, m.left_at,
       m.designation, m.department, m.status_message, m.reports_to,
       m.created_by_membership_id, m.import_id, m.mobile, m.mobile_set_by_admin, m.joined_on, m.employment_type
FROM   identity.tenant_memberships m
JOIN   identity.persons p ON p.id = m.person_id
CROSS  JOIN LATERAL (SELECT (CASE sqlc.arg('sort_field')::text
         WHEN 'name' THEN lower(p.first_name || ' ' || p.last_name)
         WHEN 'joined_on' THEN coalesce(to_char(m.joined_on, 'YYYY-MM-DD'), CASE WHEN sqlc.arg('descending')::bool THEN '' ELSE '9999' END)
         ELSE to_char(m.joined_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS.US')
       END)::text AS sort_key) k
WHERE  m.tenant_id = sqlc.arg('tenant_id')::uuid
  AND  (sqlc.arg('status_filter')::text = 'all' OR m.status = sqlc.arg('status_filter')::text)
  AND  (sqlc.narg('reports_to')::uuid IS NULL OR m.reports_to = sqlc.narg('reports_to')::uuid)
  AND  (sqlc.arg('manager_filter')::text = ''
        OR (sqlc.arg('manager_filter')::text = 'none' AND m.reports_to IS NULL)
        OR (sqlc.arg('manager_filter')::text = 'left' AND EXISTS (
              SELECT 1 FROM identity.tenant_memberships mgr
              WHERE  mgr.id = m.reports_to AND mgr.tenant_id = m.tenant_id AND mgr.status = 'left')))
  AND  (sqlc.narg('import_id')::uuid IS NULL OR m.import_id = sqlc.narg('import_id')::uuid)
  AND  (sqlc.narg('role_id')::uuid IS NULL OR EXISTS (
              SELECT 1 FROM identity.role_assignments ra
              WHERE  ra.membership_id = m.id AND ra.role_id = sqlc.narg('role_id')::uuid))
  -- the directory search (C3-2): `search_pattern` is a LIKE pattern, '' = no search; it matches the
  -- person's name (first and last), the email, the member's designation or department. Behind
  -- row-level security Postgres cannot serve a LIKE or a trigram operator from an index (they are not
  -- leakproof: proleakproof is false for textlike, texticlike and lower(text), measured), so the walk
  -- is bounded another way: the tenant's own members (idx_memberships_tenant) and a primary-key probe
  -- of the person per candidate. A company is thousands of members, never the whole platform.
  AND  (sqlc.arg('search_pattern')::text = ''
        OR m.designation ILIKE sqlc.arg('search_pattern')::text
        OR m.department  ILIKE sqlc.arg('search_pattern')::text
        OR (p.first_name || ' ' || p.last_name) ILIKE sqlc.arg('search_pattern')::text
        OR p.email ILIKE sqlc.arg('search_pattern')::text)
  AND  (sqlc.arg('department')::text = '' OR lower(m.department) = lower(sqlc.arg('department')::text))
  AND  (sqlc.arg('employment_type')::text = '' OR m.employment_type = sqlc.arg('employment_type')::text)
  AND  (sqlc.narg('after_id')::uuid IS NULL OR EXISTS (
              SELECT 1
              FROM   identity.tenant_memberships c
              JOIN   identity.persons cp ON cp.id = c.person_id
              CROSS  JOIN LATERAL (SELECT (CASE sqlc.arg('sort_field')::text
                       WHEN 'name' THEN lower(cp.first_name || ' ' || cp.last_name)
                       WHEN 'joined_on' THEN coalesce(to_char(c.joined_on, 'YYYY-MM-DD'), CASE WHEN sqlc.arg('descending')::bool THEN '' ELSE '9999' END)
                       ELSE to_char(c.joined_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS.US')
                     END)::text AS sort_key) ck
              WHERE  c.id = sqlc.narg('after_id')::uuid AND c.tenant_id = m.tenant_id
                AND  CASE WHEN sqlc.arg('descending')::bool
                          THEN (k.sort_key, m.id) < (ck.sort_key, c.id)
                          ELSE (k.sort_key, m.id) > (ck.sort_key, c.id) END))
ORDER  BY CASE WHEN sqlc.arg('descending')::bool THEN k.sort_key END DESC,
          CASE WHEN NOT sqlc.arg('descending')::bool THEN k.sort_key END ASC,
          CASE WHEN sqlc.arg('descending')::bool THEN m.id END DESC,
          m.id ASC
LIMIT  sqlc.arg('limit');

-- name: ListMembershipsByEmailsInTenant :many
-- The bulk import's duplicate check (plan 2026-12-07): the members of ONE tenant, any status,
-- whose person holds one of the emails. The tenant is an explicit predicate, not only row-level
-- security: the import's unit of work runs under the platform scope, where RLS is bypassed
-- (pre-flight F16). One probe of the unique email index per address, then the
-- uq_memberships_person_tenant probe of (person, tenant).
SELECT p.email,
       m.id, m.person_id, m.tenant_id, m.status, m.joined_at, m.left_at,
       m.designation, m.department, m.status_message, m.reports_to,
       m.created_by_membership_id, m.import_id, m.mobile, m.mobile_set_by_admin, m.joined_on, m.employment_type
FROM   identity.persons p
JOIN   identity.tenant_memberships m ON m.person_id = p.id AND m.tenant_id = sqlc.arg(tenant_id)::uuid
WHERE  p.email = ANY(sqlc.arg(emails)::text[]);

-- name: ListCurrentRefsForPersons :many
-- The current (active or inactive) memberships of each of the persons (owner decision 3,
-- 2026-12-08: the bulk import refuses a LeadKart staff row). One statement for every person.
-- Cross-tenant: runs under the platform scope.
SELECT id, person_id, tenant_id, status
FROM   identity.tenant_memberships
WHERE  person_id = ANY(sqlc.arg(person_ids)::uuid[])
  AND  status IN ('active', 'inactive')
ORDER  BY person_id, tenant_id;

-- name: CountMembershipsByStatusInTenant :many
-- One row per status present in the tenant: the counts behind the status chips
-- of the users list. One index range scan of the tenant's rows.
SELECT status, count(*)::bigint AS total
FROM   identity.tenant_memberships
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
GROUP  BY status;

-- name: ListCurrentMembershipsByMobiles :many
-- The members of ONE tenant who have not left and hold one of the mobiles (lane OW): the owner an
-- imported customer names by its Owner mobile, and the team import's clash check. At most one per
-- mobile (uq_memberships_tenant_mobile, whose partial predicate this statement repeats so the planner
-- probes it). tenant_id is bound explicitly on top of RLS: the team import's unit of work runs under
-- the platform scope. Nothing but the id, the mobile and who set it is selected.
SELECT id, mobile::text AS mobile, mobile_set_by_admin
FROM   identity.tenant_memberships
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
  AND  mobile = ANY(sqlc.arg(mobiles)::text[])
  AND  mobile IS NOT NULL
  AND  status <> 'left';
