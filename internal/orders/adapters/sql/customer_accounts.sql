-- Orders module — customer accounts and the credit gate (migration 20261130040003).
-- Tenant scoping is enforced by RLS; every WHERE keys on tenant_id anyway.

-- name: LockCustomerAccount :exec
-- Serialises the writers of ONE customer's credit position (an account change, a confirm that
-- reads the exposure). A transaction-scoped advisory lock on (tenant, lead): there may be no
-- account row yet (no row = all defaults), so there is no row to lock. Lock order: order row, then this.
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg('tenant_id')::text || ':' || sqlc.arg('customer_lead_id')::text, 0));

-- name: GetCustomerAccount :one
SELECT tenant_id, customer_lead_id, terms_days, limit_paise, hold, hold_reason, version,
       updated_by_membership_id, updated_at
FROM   orders.customer_accounts
WHERE  tenant_id        = sqlc.arg('tenant_id')
AND    customer_lead_id = sqlc.arg('customer_lead_id');

-- name: UpsertCustomerAccount :exec
INSERT INTO orders.customer_accounts (
    tenant_id, customer_lead_id, terms_days, limit_paise, hold, hold_reason, version,
    created_by_membership_id, updated_by_membership_id, updated_at
) VALUES (
    sqlc.arg('tenant_id'), sqlc.arg('customer_lead_id'), sqlc.narg('terms_days'), sqlc.narg('limit_paise'),
    sqlc.arg('hold'), sqlc.arg('hold_reason'), sqlc.arg('version'), sqlc.arg('updated_by'), sqlc.arg('updated_by'), sqlc.arg('updated_at')
)
ON CONFLICT (tenant_id, customer_lead_id) DO UPDATE SET
    terms_days = EXCLUDED.terms_days, limit_paise = EXCLUDED.limit_paise, hold = EXCLUDED.hold,
    hold_reason = EXCLUDED.hold_reason, version = EXCLUDED.version,
    updated_by_membership_id = EXCLUDED.updated_by_membership_id, updated_at = EXCLUDED.updated_at;

-- name: InsertCustomerAccountHistory :exec
INSERT INTO orders.customer_account_history (
    id, tenant_id, customer_lead_id, version, terms_days, limit_paise, hold, hold_reason, reason,
    created_by_membership_id, changed_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('customer_lead_id'), sqlc.arg('version'),
    sqlc.narg('terms_days'), sqlc.narg('limit_paise'), sqlc.arg('hold'), sqlc.arg('hold_reason'),
    sqlc.arg('reason'), sqlc.arg('changed_by'), sqlc.arg('changed_at')
);

-- name: CustomerExposure :one
-- What one customer owes or will owe: open receivables (their oldest due date too) and the
-- unpaid part of orders confirmed or packed but not yet invoiced. Each part reads one partial index.
SELECT
    COALESCE((SELECT SUM(r.outstanding_paise) FROM orders.receivables r
              WHERE r.tenant_id = sqlc.arg('tenant_id') AND r.customer_lead_id = sqlc.arg('customer_lead_id')
              AND   r.outstanding_paise >= 1), 0)::bigint AS receivable_paise,
    (SELECT MIN(r.due_on) FROM orders.receivables r
     WHERE r.tenant_id = sqlc.arg('tenant_id') AND r.customer_lead_id = sqlc.arg('customer_lead_id')
     AND   r.outstanding_paise >= 1)::date AS oldest_due_on,
    COALESCE((SELECT SUM(r.outstanding_paise) FROM orders.receivables r
              WHERE r.tenant_id = sqlc.arg('tenant_id') AND r.customer_lead_id = sqlc.arg('customer_lead_id')
              AND   r.outstanding_paise >= 1 AND r.due_on < sqlc.arg('overdue_before')::date), 0)::bigint AS overdue_paise,
    COALESCE((SELECT SUM(GREATEST(o.grand_total_paise - pay.net, 0))
              FROM orders.orders o
              CROSS JOIN LATERAL (
                  SELECT COALESCE(SUM(CASE WHEN p.kind IN ('refund', 'cheque_return') THEN -p.amount_paise ELSE p.amount_paise END), 0)::bigint AS net
                  FROM orders.payments p
                  WHERE p.tenant_id = o.tenant_id AND p.order_id = o.id) pay
              WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.customer_lead_id = sqlc.arg('customer_lead_id')
              AND   o.state IN ('confirmed', 'packed')), 0)::bigint AS unbilled_paise;
