-- Purchase module — the credits of one opening-balances import (apply credit 3): what the import's opening payables owe
-- now, for the preview and the confirm of "apply credit oldest first". Tenant scoping is enforced by RLS; every WHERE
-- keys on tenant_id anyway. An opening payable carries its own outstanding, so no other table is read.

-- name: ImportCreditDocuments :many
-- The import's credits (outstanding below zero: an advance, an on-account payment) and open bills (a bill or
-- difference owing at least 1), every supplier: the import's openings by idx_purchase_opening_payables_import
-- (tenant_id, import_id). No order: the caller groups by supplier and sorts what it reads.
SELECT supplier_id, id AS document_id, kind, number, bill_date, due_on, outstanding_paise
FROM   purchase.opening_payables
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    import_id = sqlc.arg('import_id')
AND    (outstanding_paise < 0 OR (kind <> 'on_account' AND outstanding_paise >= 1));

-- name: ImportPartyCreditDocuments :many
-- The credits and open bills of one supplier, read under the supplier's money lock when the confirm writes: the
-- supplier's openings by idx_purchase_opening_payables_supplier (tenant_id, supplier_id). The import is not in the
-- statement (under a generic plan the planner walked the import's index and filtered by supplier, a read of the whole
-- import per supplier): a supplier holds a few openings, and the adapter keeps the import's.
SELECT supplier_id, id AS document_id, import_id, kind, number, bill_date, due_on, outstanding_paise
FROM   purchase.opening_payables
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    supplier_id = sqlc.arg('supplier_id')
AND    cancelled_at IS NULL
AND    (outstanding_paise < 0 OR (kind <> 'on_account' AND outstanding_paise >= 1));

-- name: ImportHasOpenings :one
-- Whether the company has any opening payable of the import: the answer of an unknown import (404), by the same index.
SELECT EXISTS (SELECT 1 FROM purchase.opening_payables WHERE tenant_id = sqlc.arg('tenant_id') AND import_id = sqlc.arg('import_id'))::boolean;
