-- Orders module — CreditNote queries (BRD §A-014). Append-only. Tenant
-- scoping via RLS. A note carries its GST by line and head (GOR-I6).

-- name: InsertCreditNote :exec
INSERT INTO orders.credit_notes (
    id, tenant_id, invoice_id,
    number_kind, number_financial_year, number_seq, number_display,
    reason, amount_paise,
    issued_at, issued_by_membership_id,
    taxable_value_paise, cgst_paise, sgst_paise, igst_paise, round_off_paise, lines,
    opening_receivable_id, seller, buyer, reverses_credit_note_id
) VALUES (
    $1, $2, $3,
    $4, $5, $6, $7,
    $8, $9,
    $10, $11,
    $12, $13, $14, $15, $16, $17,
    $18, $19, $20, $21
);

-- name: GetCreditNoteByID :one
SELECT sqlc.embed(n), r.requested_at, r.restocked_at,
       r.reversal_request_id, r.reversal_requested_at, r.reversal_requested_by, r.reversal_operator_person_id, r.reversal_reason, r.reversal_refusal
FROM   orders.credit_notes n
LEFT   JOIN orders.credit_note_restocks r ON r.tenant_id = n.tenant_id AND r.credit_note_id = n.id
WHERE  n.id = $1;

-- name: ListCreditNotesByInvoice :many
-- The notes of one invoice, oldest first (LB-9 and the mint's cap check): at most
-- creditnote.MaxCreditNotesPerInvoice credit notes plus one cancellation note. Names its company
-- (RG2-M11), served by idx_orders_credit_notes_tenant_invoice.
SELECT sqlc.embed(n), r.requested_at, r.restocked_at,
       r.reversal_request_id, r.reversal_requested_at, r.reversal_requested_by, r.reversal_operator_person_id, r.reversal_reason, r.reversal_refusal
FROM   orders.credit_notes n
LEFT   JOIN orders.credit_note_restocks r ON r.tenant_id = n.tenant_id AND r.credit_note_id = n.id
WHERE  n.tenant_id = sqlc.arg('tenant_id')
  AND  n.invoice_id = sqlc.arg('invoice_id')
ORDER  BY n.issued_at, n.id;

-- name: ListCreditNotesByOpening :many
-- The notes of one opening bill, oldest first, served by idx_orders_credit_notes_tenant_opening.
SELECT sqlc.embed(n), r.requested_at, r.restocked_at,
       r.reversal_request_id, r.reversal_requested_at, r.reversal_requested_by, r.reversal_operator_person_id, r.reversal_reason, r.reversal_refusal
FROM   orders.credit_notes n
LEFT   JOIN orders.credit_note_restocks r ON r.tenant_id = n.tenant_id AND r.credit_note_id = n.id
WHERE  n.tenant_id = sqlc.arg('tenant_id')
  AND  n.opening_receivable_id = sqlc.arg('opening_receivable_id')::uuid
ORDER  BY n.issued_at, n.id;

-- name: InsertCreditNoteRestock :exec
INSERT INTO orders.credit_note_restocks (tenant_id, credit_note_id, requested_at)
VALUES ($1, $2, $3);

-- name: GetCreditNoteRestockForUpdate :one
SELECT requested_at, restocked_at, reversal_request_id, reversal_requested_at, reversal_requested_by, reversal_reason,
       reversal_refusal, reversal_operator_person_id
FROM   orders.credit_note_restocks
WHERE  tenant_id = sqlc.arg('tenant_id') AND credit_note_id = sqlc.arg('credit_note_id')
FOR    UPDATE;

-- name: UpdateCreditNoteRestock :exec
UPDATE orders.credit_note_restocks
SET    requested_at = sqlc.arg('requested_at'), restocked_at = sqlc.arg('restocked_at'),
       reversal_request_id = sqlc.narg('reversal_request_id'), reversal_requested_at = sqlc.narg('reversal_requested_at'),
       reversal_requested_by = sqlc.narg('reversal_requested_by'), reversal_reason = sqlc.narg('reversal_reason'),
       reversal_refusal = sqlc.narg('reversal_refusal'),
       reversal_operator_person_id = sqlc.narg('reversal_operator_person_id')
WHERE  tenant_id = sqlc.arg('tenant_id') AND credit_note_id = sqlc.arg('credit_note_id');
