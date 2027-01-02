-- Permission-elevation request queries — identity.permission_requests
-- is RLS+FORCE per ADR 0055. Reads/writes flow through RLS: only the
-- current tenant's rows are visible unless app.is_platform=true.
--
-- The at-most-one-pending-per-(membership, permission) invariant lives
-- in a partial unique index (uq_permission_requests_pending); the
-- adapter translates the SQLSTATE 23505 raised on collision into
-- permissionrequest.ErrPendingRequestExists.

-- name: InsertPermissionRequest :exec
-- Pending-state row. State / decision fields NULL at creation; only
-- populated by InsertPermissionRequestDecision once Approve/Deny/Cancel
-- fires.
INSERT INTO identity.permission_requests (
    id, tenant_id, requester_membership_id, permission_constant,
    duration_days, reason, state, created_at, updated_at
) VALUES ($1, $2, $3, $4, $5, $6, 'pending', $7, $7);

-- name: GetPermissionRequestByID :one
SELECT id, tenant_id, requester_membership_id, permission_constant,
       duration_days, reason, state, approver_membership_id,
       decided_at, decision_reason, granted_override_id, expires_at,
       created_at, updated_at
FROM   identity.permission_requests
WHERE  id = $1;

-- name: GetPermissionRequestByIDForUpdate :one
-- The aggregate-writer load (UpdateByID): takes the row lock so every writer of a
-- request (approve, deny, cancel) serialises on it and decides on a snapshot read
-- after the previous writer committed (hierarchy round 6, I2). FOR NO KEY UPDATE,
-- like the membership and person writer loads: it conflicts with every other
-- writer but not with the FOR KEY SHARE a foreign-key check takes.
SELECT id, tenant_id, requester_membership_id, permission_constant,
       duration_days, reason, state, approver_membership_id,
       decided_at, decision_reason, granted_override_id, expires_at,
       created_at, updated_at
FROM   identity.permission_requests
WHERE  id = $1
FOR NO KEY UPDATE;

-- name: UpdatePermissionRequestDecision :exec
-- Approve / Deny / Cancel sets the decision-side columns under
-- the UpdateFn pattern. State enforced at the application layer via
-- the aggregate's state machine; the SQL just writes whatever the
-- aggregate computed.
UPDATE identity.permission_requests
SET    state                  = $2,
       approver_membership_id = $3,
       decided_at             = $4,
       decision_reason        = $5,
       granted_override_id    = $6,
       expires_at             = $7,
       updated_at             = $8
WHERE  id = $1;

-- name: ListPendingPermissionRequestsForMembership :many
-- Used by the requester-side endpoint + the at-most-one-pending
-- invariant guard at handler-time pre-validation.
SELECT id, tenant_id, requester_membership_id, permission_constant,
       duration_days, reason, state, approver_membership_id,
       decided_at, decision_reason, granted_override_id, expires_at,
       created_at, updated_at
FROM   identity.permission_requests
WHERE  requester_membership_id = $1
  AND  state                   = 'pending'
ORDER  BY created_at DESC;

-- name: ListPermissionRequestsByRequesterPage :many
-- Requester-side keyset-paginated history. Cursor walks (created_at
-- DESC, id DESC). LIMIT $4 is page_size+1 per ADR 0038 "peek one extra".
SELECT id, tenant_id, requester_membership_id, permission_constant,
       duration_days, reason, state, approver_membership_id,
       decided_at, decision_reason, granted_override_id, expires_at,
       created_at, updated_at
FROM   identity.permission_requests
WHERE  requester_membership_id = $1
  AND  (created_at, id) < ($2::timestamptz, $3::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  $4;

-- name: ListPermissionRequestUnder :many
-- The members whose EFFECTIVE manager is manager_id (the approver queue of a non-admin manager, ADR 0076 W10):
-- the direct reports, plus the reports of any report who has left, at any depth, through
-- idx_memberships_reports_to. UNION (not UNION ALL) dedupes, so a cycle written around the trigger still
-- terminates. The queue's walk reads the answer as a residual. The company is filtered on the answer, not in the
-- walk, so the walk stays on idx_memberships_reports_to alone.
WITH RECURSIVE under AS (
    SELECT m.id, m.status, m.tenant_id FROM identity.tenant_memberships m
    WHERE m.reports_to = sqlc.arg(manager_id)::uuid
  UNION
    SELECT c.id, c.status, c.tenant_id
    FROM   identity.tenant_memberships c
    JOIN   under u ON c.reports_to = u.id AND u.status <> 'active'
)
SELECT u.id FROM under u WHERE u.tenant_id = app.current_tenant();

-- name: ListPendingPermissionRequestsByIDs :many
-- The rows of one page of the approver queue, by the ids its walk answered in the same snapshot. No state
-- predicate: with one, a generic plan reads them through the pending index.
SELECT id, tenant_id, requester_membership_id, permission_constant,
       duration_days, reason, state, approver_membership_id,
       decided_at, decision_reason, granted_override_id, expires_at,
       created_at, updated_at
FROM   identity.permission_requests
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
  AND  id = ANY(sqlc.arg(ids)::uuid[]);

-- BEGIN generated by internal/identity/adapters/permreqsqlgen (go generate ./internal/identity/adapters, then go tool sqlc generate)
-- name: WalkPendingPermissionRequestsAsc :many
-- The approver queue (GET /permission-requests?role=approver), oldest first: a walk of idx_permission_requests_tenant_pending.
WITH RECURSIVE walk AS (
    SELECT x.id, x.created_at, x.requester_membership_id, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_at)::timestamptz AS created_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(requester_ids)::uuid[]) = 0 OR s.requester_membership_id = ANY(sqlc.arg(requester_ids)::uuid[]))
            AND (NOT sqlc.arg(narrowed)::boolean OR s.requester_membership_id = ANY(sqlc.arg(under_ids)::uuid[]))), false)::boolean AS matched
             FROM (
                 SELECT id, created_at, requester_membership_id
                 FROM   identity.permission_requests
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    state = 'pending'
             AND    created_at >= coalesce(sqlc.narg(created_from)::timestamptz, '-infinity'::timestamptz)
             AND    created_at < coalesce(sqlc.narg(created_before)::timestamptz, 'infinity'::timestamptz)
                 AND    (created_at, id) > (c.created_at, c.id)
                 ORDER  BY created_at ASC, id ASC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.created_at, x.requester_membership_id, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(requester_ids)::uuid[]) = 0 OR s.requester_membership_id = ANY(sqlc.arg(requester_ids)::uuid[]))
            AND (NOT sqlc.arg(narrowed)::boolean OR s.requester_membership_id = ANY(sqlc.arg(under_ids)::uuid[]))), false)::boolean AS matched
             FROM (
                 SELECT id, created_at, requester_membership_id
                 FROM   identity.permission_requests
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    state = 'pending'
             AND    created_at >= coalesce(sqlc.narg(created_from)::timestamptz, '-infinity'::timestamptz)
             AND    created_at < coalesce(sqlc.narg(created_before)::timestamptz, 'infinity'::timestamptz)
                 AND    (created_at, id) > (w.created_at, w.id)
                 ORDER  BY created_at ASC, id ASC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.created_at, t.requester_membership_id,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkPendingPermissionRequestsDesc :many
-- The approver queue (GET /permission-requests?role=approver), newest first: a walk of idx_permission_requests_tenant_pending.
WITH RECURSIVE walk AS (
    SELECT x.id, x.created_at, x.requester_membership_id, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_at)::timestamptz AS created_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(requester_ids)::uuid[]) = 0 OR s.requester_membership_id = ANY(sqlc.arg(requester_ids)::uuid[]))
            AND (NOT sqlc.arg(narrowed)::boolean OR s.requester_membership_id = ANY(sqlc.arg(under_ids)::uuid[]))), false)::boolean AS matched
             FROM (
                 SELECT id, created_at, requester_membership_id
                 FROM   identity.permission_requests
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    state = 'pending'
             AND    created_at >= coalesce(sqlc.narg(created_from)::timestamptz, '-infinity'::timestamptz)
             AND    created_at < coalesce(sqlc.narg(created_before)::timestamptz, 'infinity'::timestamptz)
                 AND    (created_at, id) < (c.created_at, c.id)
                 ORDER  BY created_at DESC, id DESC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.created_at, x.requester_membership_id, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(requester_ids)::uuid[]) = 0 OR s.requester_membership_id = ANY(sqlc.arg(requester_ids)::uuid[]))
            AND (NOT sqlc.arg(narrowed)::boolean OR s.requester_membership_id = ANY(sqlc.arg(under_ids)::uuid[]))), false)::boolean AS matched
             FROM (
                 SELECT id, created_at, requester_membership_id
                 FROM   identity.permission_requests
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    state = 'pending'
             AND    created_at >= coalesce(sqlc.narg(created_from)::timestamptz, '-infinity'::timestamptz)
             AND    created_at < coalesce(sqlc.narg(created_before)::timestamptz, 'infinity'::timestamptz)
                 AND    (created_at, id) < (w.created_at, w.id)
                 ORDER  BY created_at DESC, id DESC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.created_at, t.requester_membership_id,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));
-- END generated

-- name: ListOldestDecidablePermissionRequestsInTenant :many
-- The Home's approvals widget (reviews FG-I1, FA-I4): the pending requests of the tenant that ONE
-- decider may decide, read once. `decidable` is that set, oldest first, cut at window_size (the
-- queue window plus one, to know whether more wait), so it reads the pending partial index
-- idx_permission_requests_tenant_pending from its start and stops, however long the queue is.
-- Every row carries the size of that same set (`waiting`, a window count taken before the outer
-- LIMIT) and the outer LIMIT keeps its row_limit oldest: the count and the rows are one set by
-- construction. The filter is authority.Actor.MayDeny in the store's terms (command.decidableFilter):
--   excluding (nullable): never this requester (the caller's own request).
--   reports_to (nullable): only the members whose EFFECTIVE manager is that membership: the direct
--     reports, plus the reports of any report who has left, at any depth (as the queue above).
--   rank_floor (nullable): only the members the caller strictly outranks, whose rank is numerically
--     above it. A rank is authority.RankOf: the most senior effective level among the member's LIVE
--     roles, 99 (role.HierarchyLevelNoRole) with none; a level-0 role other than the Company Owner
--     system role counts as the user tier, 50 (authority.levelOf). Levels are CHECKed to 0..99, so
--     nothing needs clamping. One key probe per examined row: the requester's assignments by
--     role_assignments_pkey, each role by its (tenant_id, id) key uq_roles_tenant_id.
WITH RECURSIVE under AS (
    SELECT m.id, m.status FROM identity.tenant_memberships m WHERE m.reports_to = sqlc.narg('reports_to')::uuid
  UNION
    SELECT c.id, c.status
    FROM   identity.tenant_memberships c
    JOIN   under u ON c.reports_to = u.id AND u.status <> 'active'
), decidable AS (
    SELECT pr.id, pr.tenant_id, pr.requester_membership_id, pr.permission_constant,
           pr.duration_days, pr.reason, pr.state, pr.approver_membership_id,
           pr.decided_at, pr.decision_reason, pr.granted_override_id, pr.expires_at,
           pr.created_at, pr.updated_at
    FROM   identity.permission_requests pr
    WHERE  pr.tenant_id = sqlc.arg('tenant_id')
      AND  pr.state     = 'pending'
      AND  (sqlc.narg('excluding')::uuid IS NULL OR pr.requester_membership_id <> sqlc.narg('excluding')::uuid)
      AND  (sqlc.narg('reports_to')::uuid IS NULL OR pr.requester_membership_id IN (SELECT u.id FROM under u))
      AND  (sqlc.narg('rank_floor')::int IS NULL OR sqlc.narg('rank_floor')::int < COALESCE((
               SELECT min(CASE WHEN r.hierarchy_level = 0
                                AND NOT (r.is_system_default AND NOT r.is_super_admin AND r.name = 'Company Owner')
                               THEN 50 ELSE r.hierarchy_level END)
               FROM   identity.role_assignments ra
               JOIN   identity.roles r ON r.id = ra.role_id AND r.tenant_id = ra.tenant_id
               WHERE  ra.membership_id = pr.requester_membership_id
                 AND  ra.tenant_id     = sqlc.arg('tenant_id')
                 AND  r.is_active), 99))
    ORDER  BY pr.created_at ASC, pr.id ASC
    LIMIT  sqlc.narg('window_size') -- NULL: every one
)
SELECT d.id, d.tenant_id, d.requester_membership_id, d.permission_constant,
       d.duration_days, d.reason, d.state, d.approver_membership_id,
       d.decided_at, d.decision_reason, d.granted_override_id, d.expires_at,
       d.created_at, d.updated_at,
       (count(*) OVER ())::bigint AS waiting
FROM   decidable d
ORDER  BY d.created_at ASC, d.id ASC
LIMIT  sqlc.arg('row_limit');
