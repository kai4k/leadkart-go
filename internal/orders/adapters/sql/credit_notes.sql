-- Orders module — CreditNote queries (BRD §A-014). Append-only. Tenant
-- scoping via RLS. A note carries its GST by line and head (GOR-I6).

-- name: InsertCreditNote :exec
INSERT INTO orders.credit_notes (
    id, tenant_id, invoice_id,
    number_kind, number_financial_year, number_seq, number_display,
    reason, amount_paise,
    issued_at, issued_by_membership_id,
    taxable_value_paise, cgst_paise, sgst_paise, igst_paise, round_off_paise, lines,
    opening_receivable_id, seller, buyer
) VALUES (
    $1, $2, $3,
    $4, $5, $6, $7,
    $8, $9,
    $10, $11,
    $12, $13, $14, $15, $16, $17,
    $18, $19, $20
);

-- name: GetCreditNoteByID :one
SELECT id, tenant_id, invoice_id,
       number_kind, number_financial_year, number_seq, number_display,
       reason, amount_paise,
       issued_at, issued_by_membership_id,
       taxable_value_paise, cgst_paise, sgst_paise, igst_paise, round_off_paise, lines,
       opening_receivable_id, seller, buyer
FROM   orders.credit_notes
WHERE  id = $1;

-- name: ListCreditNotesByInvoice :many
-- The notes of one invoice, oldest first (LB-9 and the mint's cap check): at most
-- creditnote.MaxCreditNotesPerInvoice credit notes plus one cancellation note. Names its company
-- (RG2-M11), served by idx_orders_credit_notes_tenant_invoice.
SELECT id, tenant_id, invoice_id,
       number_kind, number_financial_year, number_seq, number_display,
       reason, amount_paise,
       issued_at, issued_by_membership_id,
       taxable_value_paise, cgst_paise, sgst_paise, igst_paise, round_off_paise, lines,
       opening_receivable_id, seller, buyer
FROM   orders.credit_notes
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  invoice_id = sqlc.arg('invoice_id')
ORDER  BY issued_at, id;

-- name: ListCreditNotesByOpening :many
-- The notes of one opening bill, oldest first, served by idx_orders_credit_notes_tenant_opening.
SELECT id, tenant_id, invoice_id,
       number_kind, number_financial_year, number_seq, number_display,
       reason, amount_paise,
       issued_at, issued_by_membership_id,
       taxable_value_paise, cgst_paise, sgst_paise, igst_paise, round_off_paise, lines,
       opening_receivable_id, seller, buyer
FROM   orders.credit_notes
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  opening_receivable_id = sqlc.arg('opening_receivable_id')::uuid
ORDER  BY issued_at, id;
