-- Reads of the receivables projection (migration 20261126100016) by its owners: what an order's
-- invoice still owes, as the writers of the order keep it under the order lock. Each is a probe of
-- one of the projection's unique keys, (tenant_id, order_id) or (tenant_id, invoice_id), never a
-- scan of the company's receivables.

-- name: OutstandingOfOrder :one
-- What the order's invoice still owes (the write-off checks it under the order lock).
SELECT invoice_id, outstanding_paise
FROM   orders.receivables
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    order_id  = sqlc.arg('order_id');

-- name: ReceivableOfInvoice :one
-- The order read's receivable: what was billed, received, credited, written off and applied in and out, and what is
-- still outstanding, as Go's projection works it out (the web never re-computes it).
SELECT billed_paise, received_paise, credited_paise, written_off_paise, charges_paise, applied_in_paise, applied_out_paise, outstanding_paise
FROM   orders.receivables
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    invoice_id = sqlc.arg('invoice_id');
