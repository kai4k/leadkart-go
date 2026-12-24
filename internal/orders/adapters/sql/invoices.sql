-- Orders module — Invoice queries (BRD §A-014). Append-only. Tenant scoping
-- via RLS. The issuer is a pair (migration 20261217010004): the member, or the operator's person with no
-- membership; exactly one is set.

-- name: InsertInvoice :exec
INSERT INTO orders.invoices (
    id, tenant_id, order_id,
    number_kind, number_financial_year, number_seq, number_display,
    line_items, tax_lines, subtotal_paise, tax_paise, grand_total_paise,
    issued_at, issued_by_membership_id, terms_days, due_on,
    company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise,
    issued_by_operator_person_id,
    customer_lead_id, buyer_name, buyer_gstin,
    seller_gstin, buyer, seller, payment_details, terms
) VALUES (
    $1, $2, $3,
    $4, $5, $6, $7,
    $8, $9, $10, $11, $12,
    $13, $14, $15, $16,
    $17, $18, $19, $20, $21, $22, $23,
    $24, $25, $26, $27, $28, $29, $30, $31, $32
);

-- name: GetInvoiceByID :one
SELECT id, tenant_id, order_id,
       number_kind, number_financial_year, number_seq, number_display,
       line_items, tax_lines, subtotal_paise, tax_paise, grand_total_paise,
       issued_at, issued_by_membership_id, terms_days, due_on,
       company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise,
       issued_by_operator_person_id,
       customer_lead_id, buyer_name, buyer_gstin,
    seller_gstin, buyer, seller, payment_details, terms
FROM   orders.invoices
WHERE  id = $1;

-- name: GetInvoiceByOrderID :one
SELECT id, tenant_id, order_id,
       number_kind, number_financial_year, number_seq, number_display,
       line_items, tax_lines, subtotal_paise, tax_paise, grand_total_paise,
       issued_at, issued_by_membership_id, terms_days, due_on,
       company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise,
       issued_by_operator_person_id,
       customer_lead_id, buyer_name, buyer_gstin,
    seller_gstin, buyer, seller, payment_details, terms
FROM   orders.invoices
WHERE  order_id = $1;
