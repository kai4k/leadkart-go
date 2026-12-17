-- Gapless invoice-number allocation (ADR 0063 §3). The allocator runs both
-- statements inside the order's UoW tx: a rollback rolls back the increment,
-- so the per-(tenant, FY, kind) sequence never gaps.

-- name: EnsureInvoiceNumberSequence :exec
INSERT INTO orders.invoice_number_sequences (tenant_id, financial_year, kind, last_used)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('financial_year'), sqlc.arg('kind'), 0)
ON CONFLICT (tenant_id, financial_year, kind) DO NOTHING;

-- name: AllocateInvoiceNumber :one
UPDATE orders.invoice_number_sequences
SET    last_used = last_used + 1
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  financial_year = sqlc.arg('financial_year')
  AND  kind = sqlc.arg('kind')
RETURNING last_used;

-- What the invoice and credit-note series printed in one financial year, read
-- before a company changes a document prefix (company settings asks through a
-- bridge). The last serial of each series:
-- name: ListInvoiceNumberSequencesInYear :many
SELECT kind, last_used
FROM   orders.invoice_number_sequences
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  financial_year = sqlc.arg('financial_year')
  AND  kind IN ('invoice', 'credit_note');

-- Every prefix each series printed (the text before the first "/"); the unique
-- number indexes lead with (tenant_id, ..., number_financial_year); UNION drops
-- the repeats.
-- name: ListPrintedPrefixesInYear :many
SELECT 'invoice'::text AS kind, split_part(i.number_display, '/', 1)::text AS prefix
FROM   orders.invoices i
WHERE  i.tenant_id = sqlc.arg('tenant_id')
  AND  i.number_financial_year = sqlc.arg('financial_year')
UNION
SELECT 'credit_note'::text AS kind, split_part(c.number_display, '/', 1)::text AS prefix
FROM   orders.credit_notes c
WHERE  c.tenant_id = sqlc.arg('tenant_id')
  AND  c.number_kind = 'credit_note'
  AND  c.number_financial_year = sqlc.arg('financial_year')
ORDER BY kind, prefix;
