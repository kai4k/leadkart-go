-- name: CustomerIsClosed :one
SELECT EXISTS (
    SELECT 1 FROM orders.customer_closures c
    WHERE c.tenant_id = sqlc.arg('tenant_id') AND c.customer_lead_id = sqlc.arg('lead_id') AND c.closed_at IS NOT NULL
);

-- name: CloseCustomer :exec
INSERT INTO orders.customer_closures (tenant_id, customer_lead_id, closed_at)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('lead_id'), sqlc.arg('closed_at'))
ON CONFLICT (tenant_id, customer_lead_id) DO UPDATE SET closed_at = EXCLUDED.closed_at;

-- name: ReopenCustomer :exec
UPDATE orders.customer_closures SET closed_at = NULL
WHERE tenant_id = sqlc.arg('tenant_id') AND customer_lead_id = sqlc.arg('lead_id') AND closed_at < sqlc.arg('converted_at');

-- name: CustomerHasCommerce :one
SELECT (EXISTS (SELECT 1 FROM orders.quotations q WHERE q.tenant_id = sqlc.arg('tenant_id') AND q.customer_lead_id = sqlc.arg('lead_id'))
    OR EXISTS (SELECT 1 FROM orders.orders o WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.customer_lead_id = sqlc.arg('lead_id'))
    OR EXISTS (SELECT 1 FROM orders.receivables r WHERE r.tenant_id = sqlc.arg('tenant_id') AND r.customer_lead_id = sqlc.arg('lead_id')
        AND NOT EXISTS (SELECT 1 FROM orders.opening_receivables x WHERE x.tenant_id = r.tenant_id AND x.id = r.document_id AND x.cancelled_at IS NOT NULL))
    OR EXISTS (SELECT 1 FROM orders.opening_receivables b WHERE b.tenant_id = sqlc.arg('tenant_id') AND b.customer_lead_id = sqlc.arg('lead_id') AND b.cancelled_at IS NULL)
    OR EXISTS (SELECT 1 FROM orders.receipts p WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.customer_lead_id = sqlc.arg('lead_id'))
    OR EXISTS (SELECT 1 FROM orders.cheques h WHERE h.tenant_id = sqlc.arg('tenant_id') AND h.customer_lead_id = sqlc.arg('lead_id')))::boolean AS has_commerce;

-- name: StoreCustomerLicencesIfNewer :exec
INSERT INTO orders.customer_licence_replica (tenant_id, customer_lead_id, licences, event_occurred_at)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('lead_id'), sqlc.arg('licences'), sqlc.arg('occurred_at'))
ON CONFLICT (tenant_id, customer_lead_id) DO UPDATE SET licences = EXCLUDED.licences, event_occurred_at = EXCLUDED.event_occurred_at
WHERE orders.customer_licence_replica.event_occurred_at < EXCLUDED.event_occurred_at;

-- name: GetCustomerLicences :one
SELECT COALESCE((SELECT licences FROM orders.customer_licence_replica
WHERE tenant_id = sqlc.arg('tenant_id') AND customer_lead_id = sqlc.arg('lead_id')), '[]'::jsonb)::jsonb AS licences;
