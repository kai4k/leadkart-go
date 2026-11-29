-- Orders module — CreditNote queries (BRD §A-014). Append-only. Tenant
-- scoping via RLS.

-- name: InsertCreditNote :exec
INSERT INTO orders.credit_notes (
    id, tenant_id, invoice_id,
    number_kind, number_financial_year, number_seq, number_display,
    reason, amount_paise,
    issued_at, issued_by_membership_id
) VALUES (
    $1, $2, $3,
    $4, $5, $6, $7,
    $8, $9,
    $10, $11
);

-- name: GetCreditNoteByID :one
SELECT id, tenant_id, invoice_id,
       number_kind, number_financial_year, number_seq, number_display,
       reason, amount_paise,
       issued_at, issued_by_membership_id
FROM   orders.credit_notes
WHERE  id = $1;

-- name: ListCreditNotesByInvoice :many
-- The notes of one invoice, oldest first (LB-9 and the mint's cap check): at most
-- creditnote.MaxCreditNotesPerInvoice credit notes plus one cancellation note. Names its company
-- (RG2-M11), served by idx_orders_credit_notes_tenant_invoice.
SELECT id, tenant_id, invoice_id,
       number_kind, number_financial_year, number_seq, number_display,
       reason, amount_paise,
       issued_at, issued_by_membership_id
FROM   orders.credit_notes
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  invoice_id = sqlc.arg('invoice_id')
ORDER  BY issued_at, id;
