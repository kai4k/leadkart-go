-- Orders module — the credits of one opening-balances import (apply credit 3): what the import's openings owe now,
-- for the preview and the confirm of "apply credit oldest first". Tenant scoping is enforced by RLS; every WHERE keys
-- on tenant_id anyway.

-- name: ImportCreditDocuments :many
-- The import's credits (a receivable below zero) and open bills (a bill or difference owing at least 1), every party:
-- the import's openings by idx_orders_opening_receivables_import (tenant_id, import_id), each opening's receivable a
-- probe of the projection's key in a scalar sub-select (a join became a hash join over the company's receivables under a
-- generic plan). No order: the caller groups by customer and sorts what it reads. An on-account opening owing is neither
-- (a credit reduced to nothing never owes).
SELECT x.customer_lead_id, x.document_id, x.kind, x.number, x.bill_date, x.due_on, x.outstanding_paise
FROM   (SELECT o.customer_lead_id, o.id AS document_id, o.kind, o.number, o.bill_date, o.due_on,
               (SELECT r.outstanding_paise FROM orders.receivables r
                WHERE  r.tenant_id = o.tenant_id AND r.document_kind = 'opening' AND r.document_id = o.id)::bigint AS outstanding_paise
        FROM   orders.opening_receivables o
        WHERE  o.tenant_id = sqlc.arg('tenant_id')
        AND    o.import_id = sqlc.arg('import_id')) x
WHERE  x.outstanding_paise < 0 OR (x.kind <> 'on_account' AND x.outstanding_paise >= 1);

-- name: ImportPartyCreditDocuments :many
-- The credits and open bills of one customer, read under the customer's money lock when the confirm writes: the
-- customer's openings by idx_orders_opening_receivables_customer (tenant_id, customer_lead_id), each receivable by its
-- key. The import is not in the statement (under a generic plan the planner walked the import's index and filtered by
-- customer, a read of the whole import per customer): a customer holds a few openings, and the adapter keeps the
-- import's.
SELECT x.customer_lead_id, x.document_id, x.import_id, x.kind, x.number, x.bill_date, x.due_on, x.outstanding_paise
FROM   (SELECT o.customer_lead_id, o.id AS document_id, o.import_id, o.kind, o.number, o.bill_date, o.due_on,
               (SELECT r.outstanding_paise FROM orders.receivables r
                WHERE  r.tenant_id = o.tenant_id AND r.document_kind = 'opening' AND r.document_id = o.id)::bigint AS outstanding_paise
        FROM   orders.opening_receivables o
        WHERE  o.tenant_id = sqlc.arg('tenant_id')
        AND    o.customer_lead_id = sqlc.arg('customer_lead_id')) x
WHERE  x.outstanding_paise < 0 OR (x.kind <> 'on_account' AND x.outstanding_paise >= 1);

-- name: ImportHasOpenings :one
-- Whether the company has any opening of the import: the answer of an unknown import (404), by the same index.
SELECT EXISTS (SELECT 1 FROM orders.opening_receivables o WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.import_id = sqlc.arg('import_id'))::boolean;
