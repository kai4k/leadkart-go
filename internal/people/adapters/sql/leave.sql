-- name: InsertLeaveType :exec
INSERT INTO people.leave_types (id, tenant_id, code, name, paid, unlimited, yearly_quota_half_days, carry_forward_max_half_days, half_day_allowed, active)
VALUES (@id, @tenant_id, @code, @name, @paid, @unlimited, @yearly_quota_half_days, @carry_forward_max_half_days, @half_day_allowed, @active);

-- name: GetLeaveType :one
SELECT id, tenant_id, code, name, paid, unlimited, yearly_quota_half_days, carry_forward_max_half_days, half_day_allowed, active FROM people.leave_types WHERE tenant_id = @tenant_id AND id = @id;

-- name: GetLeaveTypeForUpdate :one
SELECT id, tenant_id, code, name, paid, unlimited, yearly_quota_half_days, carry_forward_max_half_days, half_day_allowed, active FROM people.leave_types WHERE tenant_id = @tenant_id AND id = @id FOR UPDATE;

-- name: UpdateLeaveType :exec
UPDATE people.leave_types
SET code = @code, name = @name, paid = @paid, unlimited = @unlimited, yearly_quota_half_days = @yearly_quota_half_days,
    carry_forward_max_half_days = @carry_forward_max_half_days, half_day_allowed = @half_day_allowed, active = @active
WHERE tenant_id = @tenant_id AND id = @id;

-- name: ListLeaveTypes :many
SELECT id, tenant_id, code, name, paid, unlimited, yearly_quota_half_days, carry_forward_max_half_days, half_day_allowed, active FROM people.leave_types
WHERE tenant_id = @tenant_id AND (active OR NOT sqlc.arg('active_only')::boolean)
ORDER BY code, id;

-- name: ListTenantsGrantingLeave :many
SELECT DISTINCT tenant_id FROM people.leave_types WHERE active AND NOT unlimited ORDER BY tenant_id;

-- name: OpenLeaveAccount :exec
INSERT INTO people.leave_accounts (id, tenant_id, membership_id, leave_year)
VALUES (@id, @tenant_id, @membership_id, @leave_year)
ON CONFLICT (tenant_id, membership_id, leave_year) DO NOTHING;

-- name: GetLeaveAccountForUpdate :one
SELECT id, tenant_id, membership_id, leave_year FROM people.leave_accounts
WHERE tenant_id = @tenant_id AND membership_id = @membership_id AND leave_year = @leave_year FOR UPDATE;

-- name: GetLeaveAccountByIDForUpdate :one
SELECT id, tenant_id, membership_id, leave_year FROM people.leave_accounts
WHERE tenant_id = @tenant_id AND id = @id FOR UPDATE;

-- name: ListLeaveAccounts :many
SELECT id, tenant_id, membership_id, leave_year FROM people.leave_accounts
WHERE tenant_id = @tenant_id AND membership_id = ANY (@members::uuid[]) AND leave_year = @leave_year;

-- name: ListLeaveEntries :many
SELECT id, account_id, leave_type_id, kind, half_days, reason, by_membership_id, at FROM people.leave_entries
WHERE tenant_id = @tenant_id AND account_id = ANY (@accounts::uuid[])
ORDER BY at, id;

-- name: InsertLeaveEntry :exec
INSERT INTO people.leave_entries (id, tenant_id, account_id, leave_type_id, kind, half_days, reason, by_membership_id, at)
VALUES (@id, @tenant_id, @account_id, @leave_type_id, @kind, @half_days, @reason, sqlc.narg('by_membership_id'), @at);

-- name: ListLeaveRequestsOfAccounts :many
SELECT id, tenant_id, account_id, membership_id, leave_type_id, from_date, to_date, from_half, to_half, half_days, reason, state, applied_at,
       manager_at_apply, decided_by, decided_at, decision_reason, cancelled_by, cancelled_at, cancel_reason
FROM people.leave_requests
WHERE tenant_id = @tenant_id AND membership_id = ANY (@members::uuid[]) AND account_id = ANY (@accounts::uuid[])
ORDER BY applied_at, id;

-- name: InsertLeaveRequest :exec
INSERT INTO people.leave_requests (id, tenant_id, account_id, membership_id, leave_type_id, from_date, to_date, from_half, to_half, half_days, reason, state, applied_at,
       manager_at_apply, decided_by, decided_at, decision_reason, cancelled_by, cancelled_at, cancel_reason)
VALUES (@id, @tenant_id, @account_id, @membership_id, @leave_type_id, @from_date, @to_date, @from_half, @to_half, @half_days, @reason, @state, @applied_at,
        sqlc.narg('manager_at_apply'), sqlc.narg('decided_by'), sqlc.narg('decided_at'), @decision_reason, sqlc.narg('cancelled_by'), sqlc.narg('cancelled_at'), @cancel_reason);

-- name: UpdateLeaveRequest :exec
UPDATE people.leave_requests
SET state = @state, decided_by = sqlc.narg('decided_by'), decided_at = sqlc.narg('decided_at'), decision_reason = @decision_reason,
    cancelled_by = sqlc.narg('cancelled_by'), cancelled_at = sqlc.narg('cancelled_at'), cancel_reason = @cancel_reason
WHERE tenant_id = @tenant_id AND id = @id;

-- name: GetLeaveRequest :one
SELECT id, tenant_id, account_id, membership_id, leave_type_id, from_date, to_date, from_half, to_half, half_days, reason, state, applied_at,
       manager_at_apply, decided_by, decided_at, decision_reason, cancelled_by, cancelled_at, cancel_reason
FROM people.leave_requests WHERE tenant_id = @tenant_id AND id = @id;

-- name: GetLeaveRequestKeys :one
SELECT r.account_id, r.membership_id, a.leave_year FROM people.leave_requests r
JOIN people.leave_accounts a ON a.id = r.account_id AND a.tenant_id = r.tenant_id
WHERE r.tenant_id = @tenant_id AND r.id = @id;

-- name: ListLeaveRequestsOverlapping :many
SELECT id, tenant_id, account_id, membership_id, leave_type_id, from_date, to_date, from_half, to_half, half_days, reason, state, applied_at,
       manager_at_apply, decided_by, decided_at, decision_reason, cancelled_by, cancelled_at, cancel_reason
FROM people.leave_requests
WHERE tenant_id = sqlc.arg('tenant_id') AND to_date >= sqlc.arg('from_date') AND from_date <= sqlc.arg('to_date') AND state = ANY (sqlc.arg('states')::text[])
  AND (sqlc.narg('members')::uuid[] IS NULL OR membership_id = ANY (sqlc.narg('members')::uuid[]))
ORDER BY from_date, id;

-- name: ListLeaveRequestsByFromDesc :many
SELECT id, tenant_id, account_id, membership_id, leave_type_id, from_date, to_date, from_half, to_half, half_days, reason, state, applied_at,
       manager_at_apply, decided_by, decided_at, decision_reason, cancelled_by, cancelled_at, cancel_reason
FROM people.leave_requests
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('members')::uuid[] IS NULL OR membership_id = ANY (sqlc.narg('members')::uuid[]))
  AND (sqlc.narg('states')::text[] IS NULL OR state = ANY (sqlc.narg('states')::text[]))
  AND (sqlc.narg('types')::uuid[] IS NULL OR leave_type_id = ANY (sqlc.narg('types')::uuid[]))
  AND (sqlc.narg('from_from')::date IS NULL OR from_date >= sqlc.narg('from_from')::date)
  AND (sqlc.narg('from_to')::date IS NULL OR from_date <= sqlc.narg('from_to')::date)
  AND (sqlc.narg('cursor_id')::uuid IS NULL OR (from_date, id) < (sqlc.narg('cursor_value')::date, sqlc.narg('cursor_id')::uuid))
ORDER BY from_date DESC, id DESC
LIMIT sqlc.arg('page_size');

-- name: ListLeaveRequestsByFromAsc :many
SELECT id, tenant_id, account_id, membership_id, leave_type_id, from_date, to_date, from_half, to_half, half_days, reason, state, applied_at,
       manager_at_apply, decided_by, decided_at, decision_reason, cancelled_by, cancelled_at, cancel_reason
FROM people.leave_requests
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('members')::uuid[] IS NULL OR membership_id = ANY (sqlc.narg('members')::uuid[]))
  AND (sqlc.narg('states')::text[] IS NULL OR state = ANY (sqlc.narg('states')::text[]))
  AND (sqlc.narg('types')::uuid[] IS NULL OR leave_type_id = ANY (sqlc.narg('types')::uuid[]))
  AND (sqlc.narg('from_from')::date IS NULL OR from_date >= sqlc.narg('from_from')::date)
  AND (sqlc.narg('from_to')::date IS NULL OR from_date <= sqlc.narg('from_to')::date)
  AND (sqlc.narg('cursor_id')::uuid IS NULL OR (from_date, id) > (sqlc.narg('cursor_value')::date, sqlc.narg('cursor_id')::uuid))
ORDER BY from_date, id
LIMIT sqlc.arg('page_size');

-- name: ListLeaveRequestsByAppliedDesc :many
SELECT id, tenant_id, account_id, membership_id, leave_type_id, from_date, to_date, from_half, to_half, half_days, reason, state, applied_at,
       manager_at_apply, decided_by, decided_at, decision_reason, cancelled_by, cancelled_at, cancel_reason
FROM people.leave_requests
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('members')::uuid[] IS NULL OR membership_id = ANY (sqlc.narg('members')::uuid[]))
  AND (sqlc.narg('states')::text[] IS NULL OR state = ANY (sqlc.narg('states')::text[]))
  AND (sqlc.narg('types')::uuid[] IS NULL OR leave_type_id = ANY (sqlc.narg('types')::uuid[]))
  AND (sqlc.narg('from_from')::date IS NULL OR from_date >= sqlc.narg('from_from')::date)
  AND (sqlc.narg('from_to')::date IS NULL OR from_date <= sqlc.narg('from_to')::date)
  AND (sqlc.narg('cursor_id')::uuid IS NULL OR (applied_at, id) < (sqlc.narg('cursor_value')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER BY applied_at DESC, id DESC
LIMIT sqlc.arg('page_size');

-- name: ListLeaveRequestsByAppliedAsc :many
SELECT id, tenant_id, account_id, membership_id, leave_type_id, from_date, to_date, from_half, to_half, half_days, reason, state, applied_at,
       manager_at_apply, decided_by, decided_at, decision_reason, cancelled_by, cancelled_at, cancel_reason
FROM people.leave_requests
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('members')::uuid[] IS NULL OR membership_id = ANY (sqlc.narg('members')::uuid[]))
  AND (sqlc.narg('states')::text[] IS NULL OR state = ANY (sqlc.narg('states')::text[]))
  AND (sqlc.narg('types')::uuid[] IS NULL OR leave_type_id = ANY (sqlc.narg('types')::uuid[]))
  AND (sqlc.narg('from_from')::date IS NULL OR from_date >= sqlc.narg('from_from')::date)
  AND (sqlc.narg('from_to')::date IS NULL OR from_date <= sqlc.narg('from_to')::date)
  AND (sqlc.narg('cursor_id')::uuid IS NULL OR (applied_at, id) > (sqlc.narg('cursor_value')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER BY applied_at, id
LIMIT sqlc.arg('page_size');
