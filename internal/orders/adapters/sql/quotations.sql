-- Orders module — Quotation queries (ADR 0063). Tenant scoping via RLS (the
-- adapter binds app.tenant_id); WHERE clauses key on id only.

-- name: InsertQuotation :exec
INSERT INTO orders.quotations (
    id, tenant_id, customer_lead_id, state, revisions,
    approved_at, approved_by_membership_id,
    rejected_at, rejected_by_membership_id, rejection_reason,
    created_at, created_by_membership_id, number_seq, credit_terms_days, grand_total_paise
) VALUES (
    $1, $2, $3, $4, $5,
    $6, $7,
    $8, $9, $10,
    $11, $12, $13, $14, $15
);

-- name: GetQuotationByID :one
SELECT id, tenant_id, customer_lead_id, state, revisions,
       approved_at, approved_by_membership_id,
       rejected_at, rejected_by_membership_id, rejection_reason,
       created_at, created_by_membership_id, number_seq, credit_terms_days, grand_total_paise
FROM   orders.quotations
WHERE  id = $1;

-- name: GetQuotationByIDForUpdate :one
-- Row-locks the quotation for the UpdateFn transaction so concurrent revise /
-- approve / reject calls serialise.
SELECT id, tenant_id, customer_lead_id, state, revisions,
       approved_at, approved_by_membership_id,
       rejected_at, rejected_by_membership_id, rejection_reason,
       created_at, created_by_membership_id, number_seq, credit_terms_days, grand_total_paise
FROM   orders.quotations
WHERE  id = $1
FOR UPDATE;

-- name: UpdateQuotation :exec
-- Persists the mutable columns. Identity + creation facts never change.
UPDATE orders.quotations SET
    state                     = $2,
    revisions                 = $3,
    approved_at               = $4,
    approved_by_membership_id = $5,
    rejected_at               = $6,
    rejected_by_membership_id = $7,
    rejection_reason          = $8,
    credit_terms_days         = $9,
    grand_total_paise         = $10
WHERE id = $1;

-- name: ListQuotationsPage :many
-- Read model for the quotation list, newest first (sort placed:desc); the other sorts are the twins below,
-- one statement each (ADR 0089). The list shows only the CURRENT revision, so only the last element of the
-- revision history leaves the database (a one-element array: the history of a long-negotiated quotation is
-- never read here). Planned custom like ListOrdersPage: one asked status binds `state` (so the
-- (tenant, state, created) walk stays ordered), two or more bind `states`.
-- This and its twins: readers must use the custom-plan tx (gated under Custom plans only).
SELECT id, tenant_id, customer_lead_id, state, jsonb_build_array(revisions -> -1)::jsonb AS revisions,
       approved_at, approved_by_membership_id,
       rejected_at, rejected_by_membership_id, rejection_reason,
       created_at, created_by_membership_id, number_seq, credit_terms_days, grand_total_paise
FROM   orders.quotations q
WHERE  q.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('state')::text = '' OR q.state = sqlc.arg('state'))
AND    (cardinality(sqlc.arg('states')::text[]) = 0 OR q.state = ANY(sqlc.arg('states')::text[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR q.customer_lead_id = sqlc.narg('customer_lead_id'))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR q.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('placed_from')::timestamptz IS NULL OR q.created_at >= sqlc.narg('placed_from'))
AND    (sqlc.narg('placed_to')::timestamptz IS NULL OR q.created_at < sqlc.narg('placed_to'))
AND    (sqlc.narg('amount_min')::bigint IS NULL OR q.grand_total_paise >= sqlc.narg('amount_min')::bigint)
AND    (sqlc.narg('amount_max')::bigint IS NULL OR q.grand_total_paise <= sqlc.narg('amount_max')::bigint)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR q.number_seq = sqlc.narg('number_seq')::bigint)
AND    (NOT sqlc.arg('needs_approval')::boolean OR EXISTS (
         SELECT 1 FROM orders.approval_requests a
         WHERE  a.tenant_id = q.tenant_id AND a.quotation_id = q.id AND a.state = 'pending'))
AND    (q.created_at, q.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY q.created_at DESC, q.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListQuotationsByPlacedAsc :many
SELECT id, tenant_id, customer_lead_id, state, jsonb_build_array(revisions -> -1)::jsonb AS revisions,
       approved_at, approved_by_membership_id,
       rejected_at, rejected_by_membership_id, rejection_reason,
       created_at, created_by_membership_id, number_seq, credit_terms_days, grand_total_paise
FROM   orders.quotations q
WHERE  q.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('state')::text = '' OR q.state = sqlc.arg('state'))
AND    (cardinality(sqlc.arg('states')::text[]) = 0 OR q.state = ANY(sqlc.arg('states')::text[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR q.customer_lead_id = sqlc.narg('customer_lead_id'))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR q.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('placed_from')::timestamptz IS NULL OR q.created_at >= sqlc.narg('placed_from'))
AND    (sqlc.narg('placed_to')::timestamptz IS NULL OR q.created_at < sqlc.narg('placed_to'))
AND    (sqlc.narg('amount_min')::bigint IS NULL OR q.grand_total_paise >= sqlc.narg('amount_min')::bigint)
AND    (sqlc.narg('amount_max')::bigint IS NULL OR q.grand_total_paise <= sqlc.narg('amount_max')::bigint)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR q.number_seq = sqlc.narg('number_seq')::bigint)
AND    (NOT sqlc.arg('needs_approval')::boolean OR EXISTS (
         SELECT 1 FROM orders.approval_requests a
         WHERE  a.tenant_id = q.tenant_id AND a.quotation_id = q.id AND a.state = 'pending'))
AND    (q.created_at, q.id) > (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY q.created_at ASC, q.id ASC
LIMIT  sqlc.arg('row_limit');

-- name: ListQuotationsByAmountDesc :many
SELECT id, tenant_id, customer_lead_id, state, jsonb_build_array(revisions -> -1)::jsonb AS revisions,
       approved_at, approved_by_membership_id,
       rejected_at, rejected_by_membership_id, rejection_reason,
       created_at, created_by_membership_id, number_seq, credit_terms_days, grand_total_paise
FROM   orders.quotations q
WHERE  q.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('state')::text = '' OR q.state = sqlc.arg('state'))
AND    (cardinality(sqlc.arg('states')::text[]) = 0 OR q.state = ANY(sqlc.arg('states')::text[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR q.customer_lead_id = sqlc.narg('customer_lead_id'))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR q.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('placed_from')::timestamptz IS NULL OR q.created_at >= sqlc.narg('placed_from'))
AND    (sqlc.narg('placed_to')::timestamptz IS NULL OR q.created_at < sqlc.narg('placed_to'))
AND    (sqlc.narg('amount_min')::bigint IS NULL OR q.grand_total_paise >= sqlc.narg('amount_min')::bigint)
AND    (sqlc.narg('amount_max')::bigint IS NULL OR q.grand_total_paise <= sqlc.narg('amount_max')::bigint)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR q.number_seq = sqlc.narg('number_seq')::bigint)
AND    (NOT sqlc.arg('needs_approval')::boolean OR EXISTS (
         SELECT 1 FROM orders.approval_requests a
         WHERE  a.tenant_id = q.tenant_id AND a.quotation_id = q.id AND a.state = 'pending'))
AND    (q.grand_total_paise, q.id) < (sqlc.arg('cursor_amount')::bigint, sqlc.arg('cursor_id')::uuid)
ORDER  BY q.grand_total_paise DESC, q.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListQuotationsByAmountAsc :many
SELECT id, tenant_id, customer_lead_id, state, jsonb_build_array(revisions -> -1)::jsonb AS revisions,
       approved_at, approved_by_membership_id,
       rejected_at, rejected_by_membership_id, rejection_reason,
       created_at, created_by_membership_id, number_seq, credit_terms_days, grand_total_paise
FROM   orders.quotations q
WHERE  q.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('state')::text = '' OR q.state = sqlc.arg('state'))
AND    (cardinality(sqlc.arg('states')::text[]) = 0 OR q.state = ANY(sqlc.arg('states')::text[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR q.customer_lead_id = sqlc.narg('customer_lead_id'))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR q.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('placed_from')::timestamptz IS NULL OR q.created_at >= sqlc.narg('placed_from'))
AND    (sqlc.narg('placed_to')::timestamptz IS NULL OR q.created_at < sqlc.narg('placed_to'))
AND    (sqlc.narg('amount_min')::bigint IS NULL OR q.grand_total_paise >= sqlc.narg('amount_min')::bigint)
AND    (sqlc.narg('amount_max')::bigint IS NULL OR q.grand_total_paise <= sqlc.narg('amount_max')::bigint)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR q.number_seq = sqlc.narg('number_seq')::bigint)
AND    (NOT sqlc.arg('needs_approval')::boolean OR EXISTS (
         SELECT 1 FROM orders.approval_requests a
         WHERE  a.tenant_id = q.tenant_id AND a.quotation_id = q.id AND a.state = 'pending'))
AND    (q.grand_total_paise, q.id) > (sqlc.arg('cursor_amount')::bigint, sqlc.arg('cursor_id')::uuid)
ORDER  BY q.grand_total_paise ASC, q.id ASC
LIMIT  sqlc.arg('row_limit');
