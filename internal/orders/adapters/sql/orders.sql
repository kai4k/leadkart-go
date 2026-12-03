-- Orders module — Order queries (ADR 0063). Tenant scoping via RLS.

-- name: InsertOrder :exec
INSERT INTO orders.orders (
    id, tenant_id, approved_quotation_id, customer_lead_id, state,
    confirmed_items, subtotal_paise, tax_paise, grand_total_paise,
    invoice_id, consignment_note_id,
    confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at,
    completed_at, cancelled_at, cancellation_reason,
    created_at, created_by_membership_id, number_seq, seller_membership_id,
    company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise
) VALUES (
    $1, $2, $3, $4, $5,
    $6, $7, $8, $9,
    $10, $11,
    $12, $13, $14, $15, $16,
    $17, $18, $19,
    $20, $21, $22, $23,
    $24, $25, $26, $27, $28, $29, $30
);

-- name: GetOrderByID :one
SELECT id, tenant_id, approved_quotation_id, customer_lead_id, state,
       confirmed_items, subtotal_paise, tax_paise, grand_total_paise,
       invoice_id, consignment_note_id,
       confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at,
       completed_at, cancelled_at, cancellation_reason,
       created_at, created_by_membership_id, number_seq, seller_membership_id,
       credit_terms_days, credit_override_by_membership_id, credit_override_reason, credit_override_at,
       company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise
FROM   orders.orders
WHERE  id = $1;

-- name: GetOrdersByIDs :many
-- A handful of orders by primary key in one read (a cheque's allocated orders), in id order.
SELECT id, tenant_id, approved_quotation_id, customer_lead_id, state,
       confirmed_items, subtotal_paise, tax_paise, grand_total_paise,
       invoice_id, consignment_note_id,
       confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at,
       completed_at, cancelled_at, cancellation_reason,
       created_at, created_by_membership_id, number_seq, seller_membership_id,
       credit_terms_days, credit_override_by_membership_id, credit_override_reason, credit_override_at,
       company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id = ANY(sqlc.arg('ids')::uuid[])
ORDER  BY id;

-- name: GetOrderByIDForUpdate :one
-- Row-locks the order for the UpdateFn transaction so concurrent lifecycle
-- transitions serialise.
SELECT id, tenant_id, approved_quotation_id, customer_lead_id, state,
       confirmed_items, subtotal_paise, tax_paise, grand_total_paise,
       invoice_id, consignment_note_id,
       confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at,
       completed_at, cancelled_at, cancellation_reason,
       created_at, created_by_membership_id, number_seq, seller_membership_id,
       credit_terms_days, credit_override_by_membership_id, credit_override_reason, credit_override_at,
       company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise
FROM   orders.orders
WHERE  id = $1
FOR UPDATE;

-- name: UpdateOrder :exec
-- Persists the mutable lifecycle columns. Confirmed items + money totals +
-- creation facts are snapshotted at creation and never change.
UPDATE orders.orders SET
    state               = $2,
    invoice_id          = $3,
    consignment_note_id = $4,
    confirmed_at        = $5,
    packed_at           = $6,
    invoiced_at         = $7,
    dispatched_at       = $8,
    delivered_at        = $9,
    completed_at        = $10,
    cancelled_at        = $11,
    cancellation_reason = $12,
    credit_terms_days   = $13,
    credit_override_by_membership_id = $14,
    credit_override_reason = $15,
    credit_override_at  = $16
WHERE id = $1;

-- name: ListOrderNumbersByIDs :many
-- The human number of each order of a page of consignment notes (RW2-2), in one read: primary-key
-- lookups on (tenant_id, id).
SELECT id, number_seq
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  id = ANY(sqlc.arg('order_ids')::uuid[]);

-- name: ListOrdersPage :many
-- Read model for the order list. Keyset on (created_at, id) DESC per ADR 0038.
-- Filters are off at their neutral value: state '' = every state; a NULL
-- customer_lead_id / placed_from / placed_to = unbounded. created_at is the
-- order's placed instant: created_at >= placed_from AND created_at < placed_to.
SELECT id, tenant_id, approved_quotation_id, customer_lead_id, state,
       confirmed_items, subtotal_paise, tax_paise, grand_total_paise,
       invoice_id, consignment_note_id,
       confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at,
       completed_at, cancelled_at, cancellation_reason,
       created_at, created_by_membership_id, number_seq, seller_membership_id,
       credit_terms_days, credit_override_by_membership_id, credit_override_reason, credit_override_at,
       company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('state')::text = '' OR state = sqlc.arg('state'))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR customer_lead_id = sqlc.narg('customer_lead_id'))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('placed_from')::timestamptz IS NULL OR created_at >= sqlc.narg('placed_from'))
AND    (sqlc.narg('placed_to')::timestamptz IS NULL OR created_at < sqlc.narg('placed_to'))
AND    (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListOrdersPageUnfiltered :many
-- The order list as it opens (no filter, the whole company): ListOrdersPage without its catch-all
-- filters. Under a generic plan (pgx prepares, and plancache may switch after five executions) each
-- `$n IS NULL OR ...` arm is estimated at 0.5% of the rows, so the filtered statement's page is
-- estimated at one row and reading the company's orders through the tenant index and sorting them
-- prices under the ordered walk: every page would sort the company's history. This one walks
-- idx_orders_orders_tenant_created in order under either plan (EXPLAIN-gated).
SELECT id, tenant_id, approved_quotation_id, customer_lead_id, state,
       confirmed_items, subtotal_paise, tax_paise, grand_total_paise,
       invoice_id, consignment_note_id,
       confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at,
       completed_at, cancelled_at, cancellation_reason,
       created_at, created_by_membership_id, number_seq, seller_membership_id,
       credit_terms_days, credit_override_by_membership_id, credit_override_reason, credit_override_at,
       company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');
