-- Orders module — the cheque register (migration 20261130040002). A cheque is a record with a
-- life: in_hand, deposited, then cleared or bounced (or returned to the drawer). Its
-- allocations name the orders it pays; clearance writes the payment rows (payments.sql).

-- name: InsertCheque :exec
INSERT INTO orders.cheques (
    id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawee_ifsc, drawee_micr,
    drawer_name, amount_paise, cheque_date, received_on, state, presentations, notes,
    created_by_membership_id, recorded_at, updated_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('customer_lead_id'), sqlc.arg('cheque_number'),
    sqlc.arg('drawee_bank'), sqlc.arg('drawee_key'), sqlc.arg('drawee_ifsc'), sqlc.arg('drawee_micr'),
    sqlc.arg('drawer_name'), sqlc.arg('amount_paise'), sqlc.arg('cheque_date'), sqlc.arg('received_on'),
    sqlc.arg('state'), sqlc.arg('presentations'), sqlc.arg('notes'),
    sqlc.arg('recorded_by'), sqlc.arg('recorded_at'), sqlc.arg('recorded_at')
);

-- name: GetChequeForUpdate :one
-- The cheque row (C), taken under its customer's money lock. FOR NO KEY UPDATE: no cheque writer changes a key a foreign key
-- can use (UpdateChequeState writes the state and dates; uq_orders_cheques_active_number is partial), so a payment,
-- allocation or return naming the cheque (FOR KEY SHARE) never waits for its writer, while two writers still queue.
SELECT id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawee_ifsc, drawee_micr,
       drawer_name, amount_paise, cheque_date, received_on, state, presentations, deposited_on, cleared_on,
       bounced_on, returned_on, returned_reason, notes, created_by_membership_id, recorded_at, updated_at
FROM orders.cheques
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
FOR    NO KEY UPDATE;

-- name: ListChequesByIDs :many
-- The named cheques, unlocked, in id order: a deposit slip reads its cheques' customers in one batch to take their money
-- locks (ascending lead id) before it locks any cheque row. A cheque's customer never changes. One probe of the key
-- (tenant_id, id) per asked id (`LIMIT 1`: exact, the key is unique), as GetReceiptsByIDs: written as `id = ANY($2)`, a
-- generic plan walked the company's state index with the ids as a condition.
SELECT c.id, c.tenant_id, c.customer_lead_id, c.cheque_number, c.drawee_bank, c.drawee_key, c.drawee_ifsc, c.drawee_micr,
       c.drawer_name, c.amount_paise, c.cheque_date, c.received_on, c.state, c.presentations, c.deposited_on, c.cleared_on,
       c.bounced_on, c.returned_on, c.returned_reason, c.notes, c.created_by_membership_id, c.recorded_at, c.updated_at
FROM   unnest(sqlc.arg('ids')::uuid[]) AS x(id)
CROSS  JOIN LATERAL (SELECT k.id FROM orders.cheques k
                     WHERE  k.tenant_id = sqlc.arg('tenant_id') AND k.id = x.id
                     LIMIT  1) hit
JOIN   orders.cheques c ON c.tenant_id = sqlc.arg('tenant_id') AND c.id = hit.id
ORDER  BY c.id;

-- name: GetCheque :one
SELECT id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawee_ifsc, drawee_micr,
       drawer_name, amount_paise, cheque_date, received_on, state, presentations, deposited_on, cleared_on,
       bounced_on, returned_on, returned_reason, notes, created_by_membership_id, recorded_at, updated_at
FROM orders.cheques
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: UpdateChequeState :exec
UPDATE orders.cheques
SET    state = sqlc.arg('state'), presentations = sqlc.arg('presentations'),
       deposited_on = sqlc.narg('deposited_on'), cleared_on = sqlc.narg('cleared_on'),
       bounced_on = sqlc.narg('bounced_on'), returned_on = sqlc.narg('returned_on'),
       returned_reason = sqlc.arg('returned_reason'), updated_at = now()
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- The register's pages (ADR 0089), one statement per order, keyset from bounds bound by the adapter (the first page
-- binds the order's own end). due_by keeps cheques dated on or before it, dated_after those after it (a view's range
-- and the asked one intersected); the lead scope is bound as a uuid array.
-- Readers must use the custom-plan tx (pg.Transactor.JoinTxPgxTenantCustomPlans): gated under Custom plans only.

-- name: ListChequesPage :many
-- Oldest cheque date first.
SELECT id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawee_ifsc, drawee_micr,
       drawer_name, amount_paise, cheque_date, received_on, state, presentations, deposited_on, cleared_on,
       bounced_on, returned_on, returned_reason, notes, created_by_membership_id, recorded_at, updated_at
FROM orders.cheques
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('state')::text = '' OR state = sqlc.arg('state')::text)
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('due_by')::date IS NULL OR cheque_date <= sqlc.narg('due_by')::date)
AND    (sqlc.narg('dated_after')::date IS NULL OR cheque_date > sqlc.narg('dated_after')::date)
AND    (sqlc.narg('amount_min')::bigint IS NULL OR amount_paise >= sqlc.narg('amount_min')::bigint)
AND    (sqlc.narg('amount_max')::bigint IS NULL OR amount_paise <= sqlc.narg('amount_max')::bigint)
AND    (sqlc.arg('bank_prefix')::text = ''
        OR (drawee_key COLLATE "C" >= sqlc.arg('bank_prefix')::text AND drawee_key COLLATE "C" < sqlc.arg('bank_prefix')::text || chr(1114111)))
AND    (sqlc.arg('number_prefix')::text = ''
        OR (cheque_number COLLATE "C" >= sqlc.arg('number_prefix')::text AND cheque_number COLLATE "C" < sqlc.arg('number_prefix')::text || chr(1114111)))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (cheque_date, id) > (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
ORDER  BY cheque_date, id
LIMIT  sqlc.arg('row_limit');

-- name: ListChequesPageNewest :many
-- Newest first within one state (the history lists): a backward walk of idx_orders_cheques_tenant_state.
SELECT id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawee_ifsc, drawee_micr,
       drawer_name, amount_paise, cheque_date, received_on, state, presentations, deposited_on, cleared_on,
       bounced_on, returned_on, returned_reason, notes, created_by_membership_id, recorded_at, updated_at
FROM orders.cheques
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    state = sqlc.arg('state')::text
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('due_by')::date IS NULL OR cheque_date <= sqlc.narg('due_by')::date)
AND    (sqlc.narg('dated_after')::date IS NULL OR cheque_date > sqlc.narg('dated_after')::date)
AND    (sqlc.narg('amount_min')::bigint IS NULL OR amount_paise >= sqlc.narg('amount_min')::bigint)
AND    (sqlc.narg('amount_max')::bigint IS NULL OR amount_paise <= sqlc.narg('amount_max')::bigint)
AND    (sqlc.arg('bank_prefix')::text = ''
        OR (drawee_key COLLATE "C" >= sqlc.arg('bank_prefix')::text AND drawee_key COLLATE "C" < sqlc.arg('bank_prefix')::text || chr(1114111)))
AND    (sqlc.arg('number_prefix')::text = ''
        OR (cheque_number COLLATE "C" >= sqlc.arg('number_prefix')::text AND cheque_number COLLATE "C" < sqlc.arg('number_prefix')::text || chr(1114111)))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (cheque_date, id) < (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
ORDER  BY cheque_date DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListChequesByDateDesc :many
-- Newest first across every state. No state arm: the adapter sends an asked state to ListChequesPageNewest.
SELECT id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawee_ifsc, drawee_micr,
       drawer_name, amount_paise, cheque_date, received_on, state, presentations, deposited_on, cleared_on,
       bounced_on, returned_on, returned_reason, notes, created_by_membership_id, recorded_at, updated_at
FROM orders.cheques
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('due_by')::date IS NULL OR cheque_date <= sqlc.narg('due_by')::date)
AND    (sqlc.narg('dated_after')::date IS NULL OR cheque_date > sqlc.narg('dated_after')::date)
AND    (sqlc.narg('amount_min')::bigint IS NULL OR amount_paise >= sqlc.narg('amount_min')::bigint)
AND    (sqlc.narg('amount_max')::bigint IS NULL OR amount_paise <= sqlc.narg('amount_max')::bigint)
AND    (sqlc.arg('bank_prefix')::text = ''
        OR (drawee_key COLLATE "C" >= sqlc.arg('bank_prefix')::text AND drawee_key COLLATE "C" < sqlc.arg('bank_prefix')::text || chr(1114111)))
AND    (sqlc.arg('number_prefix')::text = ''
        OR (cheque_number COLLATE "C" >= sqlc.arg('number_prefix')::text AND cheque_number COLLATE "C" < sqlc.arg('number_prefix')::text || chr(1114111)))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (cheque_date, id) < (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
ORDER  BY cheque_date DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListChequesByAmountDesc :many
-- Largest amount first.
SELECT id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawee_ifsc, drawee_micr,
       drawer_name, amount_paise, cheque_date, received_on, state, presentations, deposited_on, cleared_on,
       bounced_on, returned_on, returned_reason, notes, created_by_membership_id, recorded_at, updated_at
FROM orders.cheques
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('state')::text = '' OR state = sqlc.arg('state')::text)
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('due_by')::date IS NULL OR cheque_date <= sqlc.narg('due_by')::date)
AND    (sqlc.narg('dated_after')::date IS NULL OR cheque_date > sqlc.narg('dated_after')::date)
AND    (sqlc.narg('amount_min')::bigint IS NULL OR amount_paise >= sqlc.narg('amount_min')::bigint)
AND    (sqlc.narg('amount_max')::bigint IS NULL OR amount_paise <= sqlc.narg('amount_max')::bigint)
AND    (sqlc.arg('bank_prefix')::text = ''
        OR (drawee_key COLLATE "C" >= sqlc.arg('bank_prefix')::text AND drawee_key COLLATE "C" < sqlc.arg('bank_prefix')::text || chr(1114111)))
AND    (sqlc.arg('number_prefix')::text = ''
        OR (cheque_number COLLATE "C" >= sqlc.arg('number_prefix')::text AND cheque_number COLLATE "C" < sqlc.arg('number_prefix')::text || chr(1114111)))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (amount_paise, id) < (sqlc.arg('cursor_amount')::bigint, sqlc.arg('cursor_id')::uuid)
ORDER  BY amount_paise DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ChequeAllocationOrderRefs :many
-- What a cheque's allocations name, for a page of cheques in ONE read: each order's number and its
-- invoice's printed number (none before it is invoiced), by primary key and the invoice's order key.
SELECT o.id, o.number_seq, COALESCE(i.number_display, '')::text AS invoice_number
FROM   orders.orders o
LEFT   JOIN orders.invoices i ON i.tenant_id = o.tenant_id AND i.order_id = o.id
WHERE  o.tenant_id = sqlc.arg('tenant_id')
AND    o.id = ANY(sqlc.arg('order_ids')::uuid[]);

-- name: DeleteChequeAllocations :exec
DELETE FROM orders.cheque_allocations
WHERE  tenant_id = sqlc.arg('tenant_id') AND cheque_id = sqlc.arg('cheque_id');

-- name: InsertChequeAllocation :exec
INSERT INTO orders.cheque_allocations (tenant_id, cheque_id, order_id, amount_paise, created_by_membership_id)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('cheque_id'), sqlc.arg('order_id'), sqlc.arg('amount_paise'), sqlc.arg('created_by'));

-- name: ListChequeAllocations :many
SELECT cheque_id, order_id, amount_paise, created_by_membership_id
FROM   orders.cheque_allocations
WHERE  tenant_id = sqlc.arg('tenant_id') AND cheque_id = ANY(sqlc.arg('cheque_ids')::uuid[])
ORDER  BY cheque_id, order_id;

-- name: UpsertChequeReturn :exec
-- One row per bounce; the notice, settlement and complaint dates are rewritten as they happen.
INSERT INTO orders.cheque_returns (
    id, tenant_id, cheque_id, presentation, reason, s138_eligible, memo_received_on,
    bank_charge_paise, customer_charge_paise, charged_order_id, created_by_membership_id, recorded_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('cheque_id'), sqlc.arg('presentation'),
    sqlc.arg('reason'), sqlc.arg('s138_eligible'), sqlc.arg('memo_received_on'),
    sqlc.arg('bank_charge_paise'), sqlc.arg('customer_charge_paise'), sqlc.narg('charged_order_id'),
    sqlc.arg('recorded_by'), sqlc.arg('recorded_at')
)
ON CONFLICT (tenant_id, cheque_id, presentation) DO UPDATE SET
    notice_sent_on     = sqlc.narg('notice_sent_on'),
    notice_served_on   = sqlc.narg('notice_served_on'),
    settled_on         = sqlc.narg('settled_on'),
    complaint_filed_on = sqlc.narg('complaint_filed_on');

-- name: ListChequeReturns :many
SELECT id, tenant_id, cheque_id, presentation, reason, s138_eligible, memo_received_on, bank_charge_paise,
       customer_charge_paise, charged_order_id, notice_sent_on, notice_served_on, settled_on, complaint_filed_on,
       created_by_membership_id, recorded_at
FROM orders.cheque_returns
WHERE  tenant_id = sqlc.arg('tenant_id') AND cheque_id = ANY(sqlc.arg('cheque_ids')::uuid[])
ORDER  BY cheque_id, presentation;

-- name: InsertChequeCorrection :exec
INSERT INTO orders.cheque_corrections (
    id, tenant_id, cheque_id, step, presentation, undone_date, reason, created_by_membership_id, recorded_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('cheque_id'), sqlc.arg('step'), sqlc.arg('presentation'),
    sqlc.arg('undone_date'), sqlc.arg('reason'), sqlc.arg('recorded_by'), sqlc.arg('recorded_at')
);

-- name: ListChequeCorrections :many
SELECT cheque_id, step, presentation, undone_date, reason, created_by_membership_id, recorded_at
FROM orders.cheque_corrections
WHERE  tenant_id = sqlc.arg('tenant_id') AND cheque_id = ANY(sqlc.arg('cheque_ids')::uuid[])
ORDER  BY cheque_id, recorded_at, id;

-- name: InsertBounceChargeReceivables :many
-- The customer's bounce charges on an order cancelled without a bill have no invoice receivable to sit on
-- (PBI-91 audit item 15): each is posted once as a receivable of its own, under the return's id, so a second
-- call (or one after it was cancelled) posts nothing. Any other order answers none.
INSERT INTO orders.opening_receivables (
    id, tenant_id, customer_lead_id, kind, number, bill_date, due_on, terms_days, open_paise, import_id,
    created_at, created_by_membership_id
)
SELECT v.id, v.tenant_id, o.customer_lead_id, 'bounce_charge', left('Bounce charge ' || q.cheque_number, 100),
       v.memo_received_on, v.memo_received_on, 0, v.customer_charge_paise, v.id, v.recorded_at, v.created_by_membership_id
FROM   orders.cheque_returns v
JOIN   orders.cheques q ON q.tenant_id = v.tenant_id AND q.id = v.cheque_id
JOIN   orders.orders  o ON o.tenant_id = v.tenant_id AND o.id = v.charged_order_id
WHERE  v.tenant_id = sqlc.arg('tenant_id')
AND    v.charged_order_id = sqlc.arg('order_id')
AND    v.customer_charge_paise > 0
AND    o.state = 'cancelled'
AND    NOT EXISTS (SELECT 1 FROM orders.invoices i WHERE i.tenant_id = v.tenant_id AND i.order_id = v.charged_order_id)
ON CONFLICT (tenant_id, id) DO NOTHING
RETURNING id;
