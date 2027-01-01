-- Discount and write-off approval requests (migration 20261130030001). Every statement names the
-- tenant explicitly on top of RLS. The column list follows the table order, so sqlc returns the
-- OrdersApprovalRequest model.

-- name: InsertApprovalRequest :exec
INSERT INTO orders.approval_requests (
    id, tenant_id, kind, quotation_id, revision_number, order_id, invoice_id,
    requested_value, limit_at_request, created_by_membership_id, requester_rank, reason,
    state, decided_by_membership_id, decided_at, decision_reason, write_off_id, created_at,
    subject_ref, customer_lead_id
) VALUES (
    $1, $2, $3, $4, $5, $6, $7,
    $8, $9, $10, $11, $12,
    $13, $14, $15, $16, $17, $18,
    $19, $20
);

-- name: GetApprovalRequest :one
SELECT id, tenant_id, kind, quotation_id, revision_number, order_id, invoice_id,
       requested_value, limit_at_request, created_by_membership_id, requester_rank, reason,
       state, decided_by_membership_id, decided_at, decision_reason, write_off_id, created_at,
       subject_ref, customer_lead_id, version
FROM   orders.approval_requests
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: GetApprovalRequestForUpdate :one
-- The request row (N), before the customer's money lock. FOR NO KEY UPDATE: UpdateApprovalRequest writes the decision
-- columns only (the unique indexes are partial), so the write-off the decision inserts naming it (FOR KEY SHARE) never
-- waits for a writer of the request.
SELECT id, tenant_id, kind, quotation_id, revision_number, order_id, invoice_id,
       requested_value, limit_at_request, created_by_membership_id, requester_rank, reason,
       state, decided_by_membership_id, decided_at, decision_reason, write_off_id, created_at,
       subject_ref, customer_lead_id, version
FROM   orders.approval_requests
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
FOR    NO KEY UPDATE;

-- name: UpdateApprovalRequest :exec
-- The decision columns only: a request's subject, value and requester never change.
UPDATE orders.approval_requests
SET    state                    = sqlc.arg('state'),
       decided_by_membership_id = sqlc.arg('decided_by_membership_id'),
       decided_at               = sqlc.arg('decided_at'),
       decision_reason          = sqlc.arg('decision_reason'),
       write_off_id             = sqlc.arg('write_off_id')
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: OpenApprovalRequestsForQuotation :many
-- The quotation's pending and approved discount requests, in the quotation index's own order.
SELECT id
FROM   orders.approval_requests
WHERE  tenant_id    = sqlc.arg('tenant_id')
AND    quotation_id = sqlc.arg('quotation_id')
AND    kind = 'discount' AND state IN ('pending','approved')
ORDER  BY revision_number, created_at DESC, id DESC;

-- name: ApprovedRequestForRevision :one
SELECT EXISTS (
    SELECT 1
    FROM   orders.approval_requests
    WHERE  tenant_id       = sqlc.arg('tenant_id')
    AND    quotation_id    = sqlc.arg('quotation_id')
    AND    revision_number = sqlc.arg('revision_number')
    AND    kind = 'discount' AND state = 'approved'
)::boolean;

-- name: LatestRequestForRevision :many
SELECT id, tenant_id, kind, quotation_id, revision_number, order_id, invoice_id,
       requested_value, limit_at_request, created_by_membership_id, requester_rank, reason,
       state, decided_by_membership_id, decided_at, decision_reason, write_off_id, created_at,
       subject_ref, customer_lead_id, version
FROM   orders.approval_requests
WHERE  tenant_id       = sqlc.arg('tenant_id')
AND    quotation_id    = sqlc.arg('quotation_id')
AND    revision_number = sqlc.arg('revision_number')
AND    kind = 'discount'
ORDER  BY created_at DESC, id DESC
LIMIT  1;

-- name: ListMyApprovalRequests :many
-- The requester's own requests, any state, newest first. kind '' = every kind.
SELECT id, tenant_id, kind, quotation_id, revision_number, order_id, invoice_id,
       requested_value, limit_at_request, created_by_membership_id, requester_rank, reason,
       state, decided_by_membership_id, decided_at, decision_reason, write_off_id, created_at,
       subject_ref, customer_lead_id, version
FROM   orders.approval_requests
WHERE  tenant_id                = sqlc.arg('tenant_id')
AND    created_by_membership_id = sqlc.arg('requester')
AND    (sqlc.arg('kind')::text = '' OR kind = sqlc.arg('kind')::text)
AND    (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('limit');

-- name: ListMyApprovalRequestsAsc :many
-- ListMyApprovalRequests oldest first: the same index walked backwards.
SELECT id, tenant_id, kind, quotation_id, revision_number, order_id, invoice_id,
       requested_value, limit_at_request, created_by_membership_id, requester_rank, reason,
       state, decided_by_membership_id, decided_at, decision_reason, write_off_id, created_at,
       subject_ref, customer_lead_id, version
FROM   orders.approval_requests
WHERE  tenant_id                = sqlc.arg('tenant_id')
AND    created_by_membership_id = sqlc.arg('requester')
AND    (sqlc.arg('kind')::text = '' OR kind = sqlc.arg('kind')::text)
AND    (created_at, id) > (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at, id
LIMIT  sqlc.arg('limit');

-- name: ListDecidableApprovalRequests :many
-- The decide box: pending requests of one kind the caller may decide. bounded = false lifts the
-- requester bound (the Administrator tier); has_max = false lifts the value bound (no limit).
SELECT id, tenant_id, kind, quotation_id, revision_number, order_id, invoice_id,
       requested_value, limit_at_request, created_by_membership_id, requester_rank, reason,
       state, decided_by_membership_id, decided_at, decision_reason, write_off_id, created_at,
       subject_ref, customer_lead_id, version
FROM   orders.approval_requests
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    kind      = sqlc.arg('kind')
AND    state     = 'pending'
AND    created_by_membership_id <> sqlc.arg('caller')
AND    requester_rank > sqlc.arg('caller_rank')
AND    (NOT sqlc.arg('bounded')::boolean OR created_by_membership_id = ANY(sqlc.arg('requesters')::uuid[]))
AND    (NOT sqlc.arg('has_max')::boolean OR requested_value <= sqlc.arg('max_value')::bigint)
AND    (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('limit');

-- name: ListDecidableApprovalRequestsAsc :many
-- ListDecidableApprovalRequests oldest first: the same index walked backwards.
SELECT id, tenant_id, kind, quotation_id, revision_number, order_id, invoice_id,
       requested_value, limit_at_request, created_by_membership_id, requester_rank, reason,
       state, decided_by_membership_id, decided_at, decision_reason, write_off_id, created_at,
       subject_ref, customer_lead_id, version
FROM   orders.approval_requests
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    kind      = sqlc.arg('kind')
AND    state     = 'pending'
AND    created_by_membership_id <> sqlc.arg('caller')
AND    requester_rank > sqlc.arg('caller_rank')
AND    (NOT sqlc.arg('bounded')::boolean OR created_by_membership_id = ANY(sqlc.arg('requesters')::uuid[]))
AND    (NOT sqlc.arg('has_max')::boolean OR requested_value <= sqlc.arg('max_value')::bigint)
AND    (created_at, id) > (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at, id
LIMIT  sqlc.arg('limit');

-- name: OldestDecidableApprovalRequests :many
-- The Home's window of the decide box (one kind): the longest-waiting first, at most limit rows (the
-- Home counts them, exact below the window, a floor at it).
SELECT id, tenant_id, kind, quotation_id, revision_number, order_id, invoice_id,
       requested_value, limit_at_request, created_by_membership_id, requester_rank, reason,
       state, decided_by_membership_id, decided_at, decision_reason, write_off_id, created_at,
       subject_ref, customer_lead_id, version
FROM   orders.approval_requests
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    kind      = sqlc.arg('kind')
AND    state     = 'pending'
AND    created_by_membership_id <> sqlc.arg('caller')
AND    requester_rank > sqlc.arg('caller_rank')
AND    (NOT sqlc.arg('bounded')::boolean OR created_by_membership_id = ANY(sqlc.arg('requesters')::uuid[]))
AND    (NOT sqlc.arg('has_max')::boolean OR requested_value <= sqlc.arg('max_value')::bigint)
ORDER  BY created_at, id
LIMIT  sqlc.arg('limit');
