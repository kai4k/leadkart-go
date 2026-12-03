-- Orders module — Quotation queries (ADR 0063). Tenant scoping via RLS (the
-- adapter binds app.tenant_id); WHERE clauses key on id only.

-- name: InsertQuotation :exec
INSERT INTO orders.quotations (
    id, tenant_id, customer_lead_id, state, revisions,
    approved_at, approved_by_membership_id,
    rejected_at, rejected_by_membership_id, rejection_reason,
    created_at, created_by_membership_id, number_seq, credit_terms_days
) VALUES (
    $1, $2, $3, $4, $5,
    $6, $7,
    $8, $9, $10,
    $11, $12, $13, $14
);

-- name: GetQuotationByID :one
SELECT id, tenant_id, customer_lead_id, state, revisions,
       approved_at, approved_by_membership_id,
       rejected_at, rejected_by_membership_id, rejection_reason,
       created_at, created_by_membership_id, number_seq, credit_terms_days
FROM   orders.quotations
WHERE  id = $1;

-- name: GetQuotationByIDForUpdate :one
-- Row-locks the quotation for the UpdateFn transaction so concurrent revise /
-- approve / reject calls serialise.
SELECT id, tenant_id, customer_lead_id, state, revisions,
       approved_at, approved_by_membership_id,
       rejected_at, rejected_by_membership_id, rejection_reason,
       created_at, created_by_membership_id, number_seq, credit_terms_days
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
    credit_terms_days         = $9
WHERE id = $1;

-- name: ListQuotationsPage :many
-- Read model for the quotation list. Keyset on (created_at, id) DESC per ADR
-- 0038; same filter semantics as ListOrdersPage. The list shows only the CURRENT
-- revision, so only the last element of the revision history leaves the database
-- (a one-element array: the history of a long-negotiated quotation is never read here).
SELECT id, tenant_id, customer_lead_id, state, jsonb_build_array(revisions -> -1)::jsonb AS revisions,
       approved_at, approved_by_membership_id,
       rejected_at, rejected_by_membership_id, rejection_reason,
       created_at, created_by_membership_id, number_seq, credit_terms_days
FROM   orders.quotations
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('state')::text = '' OR state = sqlc.arg('state'))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR customer_lead_id = sqlc.narg('customer_lead_id'))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('placed_from')::timestamptz IS NULL OR created_at >= sqlc.narg('placed_from'))
AND    (sqlc.narg('placed_to')::timestamptz IS NULL OR created_at < sqlc.narg('placed_to'))
AND    (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListQuotationsPageUnfiltered :many
-- The quotation list as it opens: ListQuotationsPage without its catch-all filters, so a generic plan
-- walks idx_orders_quotations_tenant_created in order instead of sorting the company's quotations
-- (the reason is on ListOrdersPageUnfiltered; EXPLAIN-gated).
SELECT id, tenant_id, customer_lead_id, state, jsonb_build_array(revisions -> -1)::jsonb AS revisions,
       approved_at, approved_by_membership_id,
       rejected_at, rejected_by_membership_id, rejection_reason,
       created_at, created_by_membership_id, number_seq, credit_terms_days
FROM   orders.quotations
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');
