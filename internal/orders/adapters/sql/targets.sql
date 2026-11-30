-- Orders module: sales targets (plans, their product lines and history) and the achievement
-- reads over them. Tenant scoping via RLS and an explicit tenant_id predicate. Every read is a
-- bounded range: a handful of months, the members of one caller's scope.
-- restrict_members false = the whole company (the Owner and Admin tier); true = the members
-- in member_ids (the caller's scope). The array is never NULL.

-- name: ListTargetPlans :many
-- The plans of the members in [period_from, period_to] (months compare as text, YYYY-MM).
SELECT id, membership_id, period, value_paise, version, updated_by, updated_at
FROM   orders.target_plans
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    period >= sqlc.arg('period_from')::text
AND    period <= sqlc.arg('period_to')::text
AND    (NOT sqlc.arg('restrict_members')::boolean OR membership_id = ANY(sqlc.arg('member_ids')::uuid[]))
ORDER  BY membership_id, period;

-- name: ListMembersWithTargetSet :many
-- Which of the members have a target for one month: a plan with a value or with product lines
-- (a cleared plan is no target). The "targets to set" row counts the others. One probe of the
-- (tenant, member, period) key per member, one of the lines' primary key per plan found.
SELECT p.membership_id
FROM   orders.target_plans p
WHERE  p.tenant_id     = sqlc.arg('tenant_id')
AND    p.period        = sqlc.arg('period')::text
AND    p.membership_id = ANY(sqlc.arg('member_ids')::uuid[])
AND    (p.value_paise IS NOT NULL OR EXISTS (
           SELECT 1 FROM orders.target_plan_lines l
           WHERE  l.tenant_id = p.tenant_id AND l.plan_id = p.id));

-- name: ListTargetPlanLines :many
SELECT p.membership_id, p.period, l.product_id, l.quantity
FROM   orders.target_plans p
JOIN   orders.target_plan_lines l ON l.tenant_id = p.tenant_id AND l.plan_id = p.id
WHERE  p.tenant_id = sqlc.arg('tenant_id')
AND    p.period >= sqlc.arg('period_from')::text
AND    p.period <= sqlc.arg('period_to')::text
AND    (NOT sqlc.arg('restrict_members')::boolean OR p.membership_id = ANY(sqlc.arg('member_ids')::uuid[]))
ORDER  BY p.membership_id, p.period, l.product_id;

-- name: LockTargetPlansOfMonth :many
-- The plans of the given members for one month, row-locked for the grid save.
SELECT id, membership_id, period, value_paise, version, updated_by, updated_at
FROM   orders.target_plans
WHERE  tenant_id     = sqlc.arg('tenant_id')
AND    period        = sqlc.arg('period')::text
AND    membership_id = ANY(sqlc.arg('member_ids')::uuid[])
ORDER  BY membership_id
FOR UPDATE;

-- name: LockTargetPlanByID :one
SELECT id, membership_id, period, value_paise, version, updated_by, updated_at
FROM   orders.target_plans
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id')
FOR UPDATE;

-- name: ListLinesOfPlans :many
SELECT plan_id, product_id, quantity
FROM   orders.target_plan_lines
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    plan_id   = ANY(sqlc.arg('plan_ids')::uuid[])
ORDER  BY plan_id, product_id;

-- name: InsertTargetPlan :execrows
-- A member-month's first plan. Two first saves of the same member-month race on the
-- (tenant, member, period) key: the second waits for the first, then inserts nothing (0 rows),
-- which the repository answers as a version conflict, never a unique-violation 500.
INSERT INTO orders.target_plans (tenant_id, id, membership_id, period, value_paise, version, updated_by, updated_at, created_by_membership_id)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('id'), sqlc.arg('membership_id'), sqlc.arg('period'),
        sqlc.narg('value_paise'), sqlc.arg('version'), sqlc.narg('updated_by'), sqlc.arg('updated_at'), sqlc.narg('updated_by'))
ON CONFLICT (tenant_id, membership_id, period) DO NOTHING;

-- name: TargetPlanVersion :one
-- The stored version of a member-month (after a lost first-save race).
SELECT version
FROM   orders.target_plans
WHERE  tenant_id     = sqlc.arg('tenant_id')
AND    membership_id = sqlc.arg('membership_id')
AND    period        = sqlc.arg('period')::text;

-- name: UpdateTargetPlan :exec
UPDATE orders.target_plans
SET    value_paise = sqlc.narg('value_paise'),
       version     = sqlc.arg('version'),
       updated_by  = sqlc.narg('updated_by'),
       updated_at  = sqlc.arg('updated_at')
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');

-- name: DeleteTargetPlanLines :exec
-- Replaces the lines of a plan (the plan itself is never deleted; the lines are its current
-- state, the history keeps every earlier set).
DELETE FROM orders.target_plan_lines
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    plan_id   = sqlc.arg('plan_id');

-- name: InsertTargetPlanLine :exec
INSERT INTO orders.target_plan_lines (tenant_id, plan_id, product_id, quantity, created_by_membership_id)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('plan_id'), sqlc.arg('product_id'), sqlc.arg('quantity'), sqlc.narg('created_by_membership_id'));

-- name: InsertTargetPlanHistory :exec
INSERT INTO orders.target_plan_history (
    tenant_id, id, plan_id, membership_id, period, version, value_paise, lines,
    created_by_membership_id, act_sub, reason, changed_at
) VALUES (
    sqlc.arg('tenant_id'), sqlc.arg('id'), sqlc.arg('plan_id'), sqlc.arg('membership_id'), sqlc.arg('period'),
    sqlc.arg('version'), sqlc.narg('value_paise'), sqlc.arg('lines'),
    sqlc.narg('created_by_membership_id'), sqlc.arg('act_sub'), sqlc.arg('reason'), sqlc.arg('changed_at')
);

-- name: ListTargetPlanHistory :many
SELECT id, plan_id, membership_id, period, version, value_paise, lines,
       created_by_membership_id, act_sub, reason, changed_at
FROM   orders.target_plan_history
WHERE  tenant_id     = sqlc.arg('tenant_id')
AND    membership_id = sqlc.arg('membership_id')
AND    period        = sqlc.arg('period')::text
ORDER  BY version DESC
LIMIT  200;

-- name: BilledByMember :many
-- What each member billed in [from, to): the ledger, pre-tax, credit notes netted.
SELECT seller_membership_id, (sum(paise))::bigint AS paise
FROM   orders.sales_ledger
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    occurred_at >= sqlc.arg('from_at')::timestamptz
AND    occurred_at <  sqlc.arg('to_at')::timestamptz
AND    (NOT sqlc.arg('restrict_members')::boolean OR seller_membership_id = ANY(sqlc.arg('member_ids')::uuid[]))
GROUP  BY seller_membership_id;

-- name: BookedByMember :many
-- What each member's orders placed in [from, to) are worth, pre-tax, cancelled ones left out.
SELECT seller_membership_id, (sum(subtotal_paise))::bigint AS paise
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    created_at >= sqlc.arg('from_at')::timestamptz
AND    created_at <  sqlc.arg('to_at')::timestamptz
AND    state <> 'cancelled'
AND    (NOT sqlc.arg('restrict_members')::boolean OR seller_membership_id = ANY(sqlc.arg('member_ids')::uuid[]))
GROUP  BY seller_membership_id;

-- name: BilledProductsByMember :many
-- Boxes billed per member and product, for the products that have a target line.
SELECT seller_membership_id, product_id, (sum(quantity))::bigint AS quantity
FROM   orders.sales_ledger
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    occurred_at >= sqlc.arg('from_at')::timestamptz
AND    occurred_at <  sqlc.arg('to_at')::timestamptz
AND    product_id = ANY(sqlc.arg('product_ids')::uuid[])
AND    seller_membership_id = ANY(sqlc.arg('member_ids')::uuid[])
GROUP  BY seller_membership_id, product_id;

-- name: BookedProductsByMember :many
SELECT o.seller_membership_id, (item->>'product_id')::uuid AS product_id,
       (sum((item->>'quantity')::bigint))::bigint AS quantity
FROM   orders.orders o
CROSS  JOIN LATERAL jsonb_array_elements(o.confirmed_items) AS item
WHERE  o.tenant_id = sqlc.arg('tenant_id')
AND    o.created_at >= sqlc.arg('from_at')::timestamptz
AND    o.created_at <  sqlc.arg('to_at')::timestamptz
AND    o.state <> 'cancelled'
AND    o.seller_membership_id = ANY(sqlc.arg('member_ids')::uuid[])
AND    (item->>'product_id')::uuid = ANY(sqlc.arg('product_ids')::uuid[])
GROUP  BY o.seller_membership_id, (item->>'product_id')::uuid;
