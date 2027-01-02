-- Orders module — Order queries (ADR 0063). Tenant scoping via RLS.

-- name: InsertOrder :exec
INSERT INTO orders.orders (
    id, tenant_id, approved_quotation_id, customer_lead_id, state,
    confirmed_items, subtotal_paise, tax_paise, grand_total_paise,
    invoice_id, consignment_note_id,
    confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at,
    completed_at, cancelled_at, cancellation_reason,
    created_at, created_by_membership_id, number_seq, seller_membership_id,
    company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise,
    credit_terms_days, credit_override_by_membership_id, credit_override_reason, credit_override_at,
    advance_required_paise, stock_state, stock_requested_at, stock_requested_by_membership_id, stock_shortfalls,
    backorder_of_order_id
) VALUES (
    $1, $2, $3, $4, $5,
    $6, $7, $8, $9,
    $10, $11,
    $12, $13, $14, $15, $16,
    $17, $18, $19,
    $20, $21, $22, $23,
    $24, $25, $26, $27, $28, $29, $30,
    $31, $32, $33, $34,
    $35, $36, $37, $38, $39,
    $40
);

-- name: GetOrderByID :one
SELECT id, tenant_id, approved_quotation_id, customer_lead_id, state,
       confirmed_items, subtotal_paise, tax_paise, grand_total_paise,
       invoice_id, consignment_note_id,
       confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at,
       completed_at, cancelled_at, cancellation_reason,
       created_at, created_by_membership_id, number_seq, seller_membership_id,
       credit_terms_days, credit_override_by_membership_id, credit_override_reason, credit_override_at,
       company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise,
       token_receipt_id, token_payment_id,
       reservation_request_id, stock_release_request_id, stock_release_requested_at, cancel_money,
       cancel_prior_state, cancel_refund_method, cancel_refund_reference, cancel_refund_on, cancelled_by_membership_id,
       cancelled_by_operator_person_id, cancel_requested_at,
       stock_release_prior_state, stock_release_reservation_request_id, stock_release_reopened_at,
       stock_release_reopened_by_membership_id,
       advance_required_paise, advance_waived, stock_state, stock_requested_at, stock_requested_by_membership_id, stock_shortfalls, stock_gap, version, delivery_corrected_at,
       backorder_of_order_id, reduced_by_membership_id, reduction_reason, reduced_at, stock_release_reason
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
       company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise,
       token_receipt_id, token_payment_id,
       reservation_request_id, stock_release_request_id, stock_release_requested_at, cancel_money,
       cancel_prior_state, cancel_refund_method, cancel_refund_reference, cancel_refund_on, cancelled_by_membership_id,
       cancelled_by_operator_person_id, cancel_requested_at,
       stock_release_prior_state, stock_release_reservation_request_id, stock_release_reopened_at,
       stock_release_reopened_by_membership_id,
       advance_required_paise, advance_waived, stock_state, stock_requested_at, stock_requested_by_membership_id, stock_shortfalls, stock_gap, version, delivery_corrected_at,
       backorder_of_order_id, reduced_by_membership_id, reduction_reason, reduced_at, stock_release_reason
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id = ANY(sqlc.arg('ids')::uuid[])
ORDER  BY id;

-- name: GetOrderByIDForUpdate :one
-- Row-locks the order (O) for the UpdateFn transaction so concurrent lifecycle transitions serialise. FOR NO KEY
-- UPDATE (plan 2 Task 3, rule R3): it conflicts with itself, never with the KEY SHARE lock a money row's foreign key
-- takes on its order, so a money write holding the customer's money lock never waits for an order. UpdateOrder writes
-- no column of a unique index, so the update keeps the weaker lock.
SELECT id, tenant_id, approved_quotation_id, customer_lead_id, state,
       confirmed_items, subtotal_paise, tax_paise, grand_total_paise,
       invoice_id, consignment_note_id,
       confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at,
       completed_at, cancelled_at, cancellation_reason,
       created_at, created_by_membership_id, number_seq, seller_membership_id,
       credit_terms_days, credit_override_by_membership_id, credit_override_reason, credit_override_at,
       company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise,
       token_receipt_id, token_payment_id,
       reservation_request_id, stock_release_request_id, stock_release_requested_at, cancel_money,
       cancel_prior_state, cancel_refund_method, cancel_refund_reference, cancel_refund_on, cancelled_by_membership_id,
       cancelled_by_operator_person_id, cancel_requested_at,
       stock_release_prior_state, stock_release_reservation_request_id, stock_release_reopened_at,
       stock_release_reopened_by_membership_id,
       advance_required_paise, advance_waived, stock_state, stock_requested_at, stock_requested_by_membership_id, stock_shortfalls, stock_gap, version, delivery_corrected_at,
       backorder_of_order_id, reduced_by_membership_id, reduction_reason, reduced_at, stock_release_reason
FROM   orders.orders
WHERE  id = $1
FOR NO KEY UPDATE;

-- name: UpdateOrder :exec
-- Persists the mutable columns. Creation facts never change.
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
    credit_override_at  = $16,
    token_receipt_id    = $17,
    token_payment_id    = $18,
    reservation_request_id     = $19,
    stock_release_request_id   = $20,
    stock_release_requested_at = $21,
    cancel_money               = $22,
    cancel_prior_state              = $23,
    cancel_refund_method            = $24,
    cancel_refund_reference         = $25,
    cancel_refund_on                = $26,
    cancelled_by_membership_id      = $27,
    cancelled_by_operator_person_id = $28,
    cancel_requested_at             = $29,
    stock_release_prior_state                 = $30,
    stock_release_reservation_request_id      = $31,
    stock_release_reopened_at                 = $32,
    stock_release_reopened_by_membership_id   = $33,
    advance_required_paise                    = $34,
    advance_waived                            = $35,
    stock_state                               = $36,
    stock_requested_at                        = $37,
    stock_shortfalls                          = $38,
    stock_gap                                 = $39,
    stock_requested_by_membership_id          = $40,
    delivery_corrected_at                     = $41,
    -- What was confirmed changes only when a short order is cut (PBI-61) or an order is amended (PBI-59).
    confirmed_items                           = $42,
    subtotal_paise                            = $43,
    tax_paise                                 = $44,
    grand_total_paise                         = $45,
    cgst_paise                                = $46,
    sgst_paise                                = $47,
    igst_paise                                = $48,
    round_off_paise                           = $49,
    reduced_by_membership_id                  = $50,
    reduction_reason                          = $51,
    reduced_at                                = $52,
    stock_release_reason                      = $53
WHERE id = $1;

-- name: ListOrderNumbersByIDs :many
-- The human number of each order of a page of consignment notes (RW2-2), in one read: one probe of the
-- primary key (tenant_id, id) per asked order (`LIMIT 1`, exact: it is the key), each asked id once,
-- as `id = ANY` took them. Written as `tenant_id = $1 AND id = ANY($2)`, a generic plan priced the
-- company at 1 / n_distinct(tenant_id) of the table (a few orders beside a long tail of small
-- companies) and walked the company's orders through idx_orders_orders_tenant_created with the ids
-- as an index filter (lane CR). The key leads with the company, so the company stays inside the probe.
SELECT o.id, o.number_seq
FROM   (SELECT DISTINCT unnest(sqlc.arg('order_ids')::uuid[]) AS id) x
CROSS  JOIN LATERAL (SELECT oo.id, oo.number_seq
                     FROM   orders.orders oo
                     WHERE  oo.tenant_id = sqlc.arg('tenant_id')::uuid
                       AND  oo.id = x.id
                     LIMIT  1) o;


-- name: ListOrdersPage :many
-- Read model for the order list, newest placed first (sort placed:desc); the other sorts are the twins below, one
-- statement each (ADR 0089). Keyset on (sort column, id). A filter is off at its neutral value: state '' and states {}
-- = every state (one asked status binds `state`, so the (tenant, state, created) walk stays ordered; two or more bind
-- `states`); a NULL customer_lead_id / placed_* / amount_* / number_seq = unbounded; a false flag = off. created_at is
-- the order's placed instant: created_at >= placed_from AND created_at < placed_to. The filters are catch-all arms, so
-- the reader plans them custom (pg.Transactor.JoinTxPgxTenantCustomPlans): a custom plan folds the neutral arms and
-- reads the filter's own index (the whole company, a placed range: idx_orders_orders_tenant_created, or
-- _tenant_amount for the amount sorts; a state: _tenant_state_created; a customer or a scope: _tenant_lead_created).
-- EXPLAIN-gated per sort and filter shape, under Custom plans only: readers must use the custom-plan tx.
SELECT id, tenant_id, approved_quotation_id, customer_lead_id, state,
       confirmed_items, subtotal_paise, tax_paise, grand_total_paise,
       invoice_id, consignment_note_id,
       confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at,
       completed_at, cancelled_at, cancellation_reason,
       created_at, created_by_membership_id, number_seq, seller_membership_id,
       credit_terms_days, credit_override_by_membership_id, credit_override_reason, credit_override_at,
       company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise,
       token_receipt_id, token_payment_id,
       reservation_request_id, stock_release_request_id, stock_release_requested_at, cancel_money,
       cancel_prior_state, cancel_refund_method, cancel_refund_reference, cancel_refund_on, cancelled_by_membership_id,
       cancelled_by_operator_person_id, cancel_requested_at,
       stock_release_prior_state, stock_release_reservation_request_id, stock_release_reopened_at,
       stock_release_reopened_by_membership_id,
       advance_required_paise, advance_waived, stock_state, stock_requested_at, stock_requested_by_membership_id, stock_shortfalls, stock_gap, version, delivery_corrected_at,
       backorder_of_order_id, reduced_by_membership_id, reduction_reason, reduced_at, stock_release_reason
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('state')::text = '' OR state = sqlc.arg('state'))
AND    (cardinality(sqlc.arg('states')::text[]) = 0 OR state = ANY(sqlc.arg('states')::text[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR customer_lead_id = sqlc.narg('customer_lead_id'))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.arg('stock_short')::boolean IS FALSE OR stock_state = 'short')
AND    (sqlc.narg('placed_from')::timestamptz IS NULL OR created_at >= sqlc.narg('placed_from'))
AND    (sqlc.narg('placed_to')::timestamptz IS NULL OR created_at < sqlc.narg('placed_to'))
AND    (sqlc.narg('amount_min')::bigint IS NULL OR grand_total_paise >= sqlc.narg('amount_min')::bigint)
AND    (sqlc.narg('amount_max')::bigint IS NULL OR grand_total_paise <= sqlc.narg('amount_max')::bigint)
AND    (NOT sqlc.arg('invoiced')::boolean OR invoice_id IS NOT NULL)
AND    (NOT sqlc.arg('dispatched')::boolean OR dispatched_at IS NOT NULL)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR number_seq = sqlc.narg('number_seq')::bigint)
AND    (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListOrdersByPlacedAsc :many
SELECT id, tenant_id, approved_quotation_id, customer_lead_id, state,
       confirmed_items, subtotal_paise, tax_paise, grand_total_paise,
       invoice_id, consignment_note_id,
       confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at,
       completed_at, cancelled_at, cancellation_reason,
       created_at, created_by_membership_id, number_seq, seller_membership_id,
       credit_terms_days, credit_override_by_membership_id, credit_override_reason, credit_override_at,
       company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise,
       token_receipt_id, token_payment_id,
       reservation_request_id, stock_release_request_id, stock_release_requested_at, cancel_money,
       cancel_prior_state, cancel_refund_method, cancel_refund_reference, cancel_refund_on, cancelled_by_membership_id,
       cancelled_by_operator_person_id, cancel_requested_at,
       stock_release_prior_state, stock_release_reservation_request_id, stock_release_reopened_at,
       stock_release_reopened_by_membership_id,
       advance_required_paise, advance_waived, stock_state, stock_requested_at, stock_requested_by_membership_id, stock_shortfalls, stock_gap, version, delivery_corrected_at,
       backorder_of_order_id, reduced_by_membership_id, reduction_reason, reduced_at, stock_release_reason
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('state')::text = '' OR state = sqlc.arg('state'))
AND    (cardinality(sqlc.arg('states')::text[]) = 0 OR state = ANY(sqlc.arg('states')::text[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR customer_lead_id = sqlc.narg('customer_lead_id'))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.arg('stock_short')::boolean IS FALSE OR stock_state = 'short')
AND    (sqlc.narg('placed_from')::timestamptz IS NULL OR created_at >= sqlc.narg('placed_from'))
AND    (sqlc.narg('placed_to')::timestamptz IS NULL OR created_at < sqlc.narg('placed_to'))
AND    (sqlc.narg('amount_min')::bigint IS NULL OR grand_total_paise >= sqlc.narg('amount_min')::bigint)
AND    (sqlc.narg('amount_max')::bigint IS NULL OR grand_total_paise <= sqlc.narg('amount_max')::bigint)
AND    (NOT sqlc.arg('invoiced')::boolean OR invoice_id IS NOT NULL)
AND    (NOT sqlc.arg('dispatched')::boolean OR dispatched_at IS NOT NULL)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR number_seq = sqlc.narg('number_seq')::bigint)
AND    (created_at, id) > (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at ASC, id ASC
LIMIT  sqlc.arg('row_limit');

-- name: ListOrdersByAmountDesc :many
SELECT id, tenant_id, approved_quotation_id, customer_lead_id, state,
       confirmed_items, subtotal_paise, tax_paise, grand_total_paise,
       invoice_id, consignment_note_id,
       confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at,
       completed_at, cancelled_at, cancellation_reason,
       created_at, created_by_membership_id, number_seq, seller_membership_id,
       credit_terms_days, credit_override_by_membership_id, credit_override_reason, credit_override_at,
       company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise,
       token_receipt_id, token_payment_id,
       reservation_request_id, stock_release_request_id, stock_release_requested_at, cancel_money,
       cancel_prior_state, cancel_refund_method, cancel_refund_reference, cancel_refund_on, cancelled_by_membership_id,
       cancelled_by_operator_person_id, cancel_requested_at,
       stock_release_prior_state, stock_release_reservation_request_id, stock_release_reopened_at,
       stock_release_reopened_by_membership_id,
       advance_required_paise, advance_waived, stock_state, stock_requested_at, stock_requested_by_membership_id, stock_shortfalls, stock_gap, version, delivery_corrected_at,
       backorder_of_order_id, reduced_by_membership_id, reduction_reason, reduced_at, stock_release_reason
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('state')::text = '' OR state = sqlc.arg('state'))
AND    (cardinality(sqlc.arg('states')::text[]) = 0 OR state = ANY(sqlc.arg('states')::text[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR customer_lead_id = sqlc.narg('customer_lead_id'))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.arg('stock_short')::boolean IS FALSE OR stock_state = 'short')
AND    (sqlc.narg('placed_from')::timestamptz IS NULL OR created_at >= sqlc.narg('placed_from'))
AND    (sqlc.narg('placed_to')::timestamptz IS NULL OR created_at < sqlc.narg('placed_to'))
AND    (sqlc.narg('amount_min')::bigint IS NULL OR grand_total_paise >= sqlc.narg('amount_min')::bigint)
AND    (sqlc.narg('amount_max')::bigint IS NULL OR grand_total_paise <= sqlc.narg('amount_max')::bigint)
AND    (NOT sqlc.arg('invoiced')::boolean OR invoice_id IS NOT NULL)
AND    (NOT sqlc.arg('dispatched')::boolean OR dispatched_at IS NOT NULL)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR number_seq = sqlc.narg('number_seq')::bigint)
AND    (grand_total_paise, id) < (sqlc.arg('cursor_amount')::bigint, sqlc.arg('cursor_id')::uuid)
ORDER  BY grand_total_paise DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListOrdersByAmountAsc :many
SELECT id, tenant_id, approved_quotation_id, customer_lead_id, state,
       confirmed_items, subtotal_paise, tax_paise, grand_total_paise,
       invoice_id, consignment_note_id,
       confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at,
       completed_at, cancelled_at, cancellation_reason,
       created_at, created_by_membership_id, number_seq, seller_membership_id,
       credit_terms_days, credit_override_by_membership_id, credit_override_reason, credit_override_at,
       company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise,
       token_receipt_id, token_payment_id,
       reservation_request_id, stock_release_request_id, stock_release_requested_at, cancel_money,
       cancel_prior_state, cancel_refund_method, cancel_refund_reference, cancel_refund_on, cancelled_by_membership_id,
       cancelled_by_operator_person_id, cancel_requested_at,
       stock_release_prior_state, stock_release_reservation_request_id, stock_release_reopened_at,
       stock_release_reopened_by_membership_id,
       advance_required_paise, advance_waived, stock_state, stock_requested_at, stock_requested_by_membership_id, stock_shortfalls, stock_gap, version, delivery_corrected_at,
       backorder_of_order_id, reduced_by_membership_id, reduction_reason, reduced_at, stock_release_reason
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('state')::text = '' OR state = sqlc.arg('state'))
AND    (cardinality(sqlc.arg('states')::text[]) = 0 OR state = ANY(sqlc.arg('states')::text[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR customer_lead_id = sqlc.narg('customer_lead_id'))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.arg('stock_short')::boolean IS FALSE OR stock_state = 'short')
AND    (sqlc.narg('placed_from')::timestamptz IS NULL OR created_at >= sqlc.narg('placed_from'))
AND    (sqlc.narg('placed_to')::timestamptz IS NULL OR created_at < sqlc.narg('placed_to'))
AND    (sqlc.narg('amount_min')::bigint IS NULL OR grand_total_paise >= sqlc.narg('amount_min')::bigint)
AND    (sqlc.narg('amount_max')::bigint IS NULL OR grand_total_paise <= sqlc.narg('amount_max')::bigint)
AND    (NOT sqlc.arg('invoiced')::boolean OR invoice_id IS NOT NULL)
AND    (NOT sqlc.arg('dispatched')::boolean OR dispatched_at IS NOT NULL)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR number_seq = sqlc.narg('number_seq')::bigint)
AND    (grand_total_paise, id) > (sqlc.arg('cursor_amount')::bigint, sqlc.arg('cursor_id')::uuid)
ORDER  BY grand_total_paise ASC, id ASC
LIMIT  sqlc.arg('row_limit');

-- name: OrderLeadByID :many
-- The customer lead of one order, for the lead scope another module applies to the order's documents, with
-- what Dispatch asks of its goods: the state, and whether a credit note took any of them back.
SELECT o.customer_lead_id, o.state,
       EXISTS (SELECT 1
               FROM   orders.invoices i
               JOIN   orders.credit_notes c ON c.tenant_id = i.tenant_id AND c.invoice_id = i.id
               WHERE  i.tenant_id = o.tenant_id AND i.order_id = o.id
               AND    jsonb_path_exists(c.lines, '$[*].returns[*]')
               AND    NOT EXISTS (SELECT 1 FROM orders.credit_notes d
                                  WHERE d.tenant_id = c.tenant_id AND d.reverses_credit_note_id = c.id)) AS goods_returned
FROM   orders.orders o
WHERE  o.tenant_id = sqlc.arg('tenant_id')
AND    o.id        = sqlc.arg('id')
LIMIT  1;

-- name: ListBackorders :many
SELECT id, number_seq FROM orders.orders
WHERE backorder_of_order_id = $1
ORDER BY number_seq;
