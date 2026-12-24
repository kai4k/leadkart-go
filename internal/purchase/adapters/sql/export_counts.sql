-- name: CountPayablesCapped :one
-- How many payables [ListPayablesPage] would list, read at most row_cap of them: the export's size probe.
SELECT count(*) FROM (
    SELECT 1
    FROM   purchase.bills b
    WHERE  b.tenant_id = sqlc.arg('tenant_id')
    AND    b.outstanding_paise > 0
    AND    NOT sqlc.arg('missing_bill_number')::boolean
    AND    (sqlc.narg('supplier_id')::uuid IS NULL OR b.supplier_id = sqlc.narg('supplier_id')::uuid)
    AND    (sqlc.narg('min_days_past_due')::integer IS NULL OR b.due_on <= sqlc.arg('today')::date - sqlc.narg('min_days_past_due')::integer)
    AND    (sqlc.narg('max_days_past_due')::integer IS NULL OR b.due_on >= sqlc.arg('today')::date - sqlc.narg('max_days_past_due')::integer)
    UNION ALL
    SELECT 1
    FROM   purchase.opening_payables o
    WHERE  o.tenant_id = sqlc.arg('tenant_id')
    AND    o.outstanding_paise > 0
    AND    (NOT sqlc.arg('missing_bill_number')::boolean OR (o.kind = 'bill' AND o.number = ''))
    AND    (sqlc.narg('supplier_id')::uuid IS NULL OR o.supplier_id = sqlc.narg('supplier_id')::uuid)
    AND    (sqlc.narg('min_days_past_due')::integer IS NULL OR o.due_on <= sqlc.arg('today')::date - sqlc.narg('min_days_past_due')::integer)
    AND    (sqlc.narg('max_days_past_due')::integer IS NULL OR o.due_on >= sqlc.arg('today')::date - sqlc.narg('max_days_past_due')::integer)
    LIMIT  sqlc.arg('row_cap')
) capped;
