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

-- name: ListPendingPermissionRequestsInTenantPage :many
-- The tenant's pending queue (state=pending), keyset-paginated (created_at
-- DESC, id DESC); the approver queue filters it through the authority policy.
-- Backed by idx_permission_requests_tenant_pending (migration 20261120000003).
-- RLS already scopes the rows to the transaction's tenant; the explicit
-- tenant_id predicate keeps the plan on the partial index.
-- $5 (nullable): only the requests of members whose EFFECTIVE manager is that membership
-- (the approver queue of a non-admin manager, ADR 0076 W10): the direct reports, plus
-- the reports of any report who has left, at any depth, through idx_memberships_reports_to.
-- UNION (not UNION ALL) dedupes, so a cycle written around the trigger still terminates.
WITH RECURSIVE under AS (
    SELECT m.id, m.status FROM identity.tenant_memberships m WHERE m.reports_to = $5::uuid
  UNION
    SELECT c.id, c.status
    FROM   identity.tenant_memberships c
    JOIN   under u ON c.reports_to = u.id AND u.status <> 'active'
)
SELECT pr.id, pr.tenant_id, pr.requester_membership_id, pr.permission_constant,
       pr.duration_days, pr.reason, pr.state, pr.approver_membership_id,
       pr.decided_at, pr.decision_reason, pr.granted_override_id, pr.expires_at,
       pr.created_at, pr.updated_at
FROM   identity.permission_requests pr
WHERE  pr.tenant_id = $1
  AND  pr.state     = 'pending'
  AND  (pr.created_at, pr.id) < ($2::timestamptz, $3::uuid)
  AND  ($5::uuid IS NULL OR pr.requester_membership_id IN (SELECT u.id FROM under u))
ORDER  BY pr.created_at DESC, pr.id DESC
LIMIT  $4;

-- name: ListOldestPendingPermissionRequestsInTenant :many
-- The longest-waiting pending requests of the tenant, ONE bounded window (created_at ASC, id ASC,
-- no cursor): what the Home's approvals widget reads, so its cost is a constant however many
-- requests wait (review FG-I1). The same filter as the queue above ($3 nullable: only the
-- requests of members whose effective manager is that membership), read backwards through the
-- same partial index idx_permission_requests_tenant_pending.
WITH RECURSIVE under AS (
    SELECT m.id, m.status FROM identity.tenant_memberships m WHERE m.reports_to = $3::uuid
  UNION
    SELECT c.id, c.status
    FROM   identity.tenant_memberships c
    JOIN   under u ON c.reports_to = u.id AND u.status <> 'active'
)
SELECT pr.id, pr.tenant_id, pr.requester_membership_id, pr.permission_constant,
       pr.duration_days, pr.reason, pr.state, pr.approver_membership_id,
       pr.decided_at, pr.decision_reason, pr.granted_override_id, pr.expires_at,
       pr.created_at, pr.updated_at
FROM   identity.permission_requests pr
WHERE  pr.tenant_id = $1
  AND  pr.state     = 'pending'
  AND  ($3::uuid IS NULL OR pr.requester_membership_id IN (SELECT u.id FROM under u))
ORDER  BY pr.created_at ASC, pr.id ASC
LIMIT  $2;

-- name: CountPendingPermissionRequestsInTenantCapped :one
-- How many pending requests wait for the caller, counted up to a cap ($2): the count is taken over a
-- LIMITed subquery, so it reads at most $2 index entries however long the queue is (review FG-I1).
-- Same filter as the queue ($3 nullable: only the requests of members whose effective manager is that
-- membership) and never the caller's own request ($4, a membership id).
WITH RECURSIVE under AS (
    SELECT m.id, m.status FROM identity.tenant_memberships m WHERE m.reports_to = $3::uuid
  UNION
    SELECT c.id, c.status
    FROM   identity.tenant_memberships c
    JOIN   under u ON c.reports_to = u.id AND u.status <> 'active'
)
SELECT count(*)::bigint AS waiting
FROM (
    SELECT 1
    FROM   identity.permission_requests pr
    WHERE  pr.tenant_id = $1
      AND  pr.state     = 'pending'
      AND  ($4::uuid IS NULL OR pr.requester_membership_id <> $4::uuid)
      AND  ($3::uuid IS NULL OR pr.requester_membership_id IN (SELECT u.id FROM under u))
    ORDER  BY pr.created_at ASC, pr.id ASC -- the order does not matter to a count; it pins the plan to the pending index walked from its start, never a scan of the table
    LIMIT  $2
) capped;
