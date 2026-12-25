-- The stock reports: each batch with its ledger over [from_at, until_at).

-- name: StockLedgerByBatch :many
-- shortcut: sums each batch's whole ledger before until_at, keep month-end balances when a company's ledger makes this slow.
SELECT p.id AS product_id, p.name AS product_name, b.id AS batch_id,
       COALESCE(b.batch_number, '')::text AS batch_number, b.expiry_date,
       COALESCE(NULLIF(b.manufacturer_name, ''), p.manufacturer, '')::text AS manufacturer,
       b.purchase_price_paise, b.mrp_paise, b.quantity_on_hand, b.quantity_quarantined,
       l.opening, l.received, l.issued, l.adjusted, l.moved
FROM inventory.batches b
JOIN inventory.products p ON p.tenant_id = b.tenant_id AND p.id = b.product_id
CROSS JOIN LATERAL (
    SELECT COALESCE(SUM(m.quantity) FILTER (WHERE m.occurred_at < sqlc.arg(from_at)), 0)::bigint AS opening,
           COALESCE(SUM(m.quantity) FILTER (WHERE m.occurred_at >= sqlc.arg(from_at) AND m.type = ANY(sqlc.arg(received_types)::text[])), 0)::bigint AS received,
           COALESCE(-SUM(m.quantity) FILTER (WHERE m.occurred_at >= sqlc.arg(from_at) AND m.type = ANY(sqlc.arg(issued_types)::text[])), 0)::bigint AS issued,
           COALESCE(SUM(m.quantity) FILTER (WHERE m.occurred_at >= sqlc.arg(from_at) AND m.type = ANY(sqlc.arg(adjusted_types)::text[])), 0)::bigint AS adjusted,
           (COUNT(*) FILTER (WHERE m.occurred_at >= sqlc.arg(from_at)) > 0)::boolean AS moved
    FROM inventory.stock_movements m
    WHERE m.tenant_id = b.tenant_id AND m.batch_id = b.id AND m.occurred_at < sqlc.arg(until_at)
      AND m.type = ANY(sqlc.arg(ledger_types)::text[])
) l
WHERE b.tenant_id = sqlc.arg(tenant_id)
  AND (sqlc.narg(product_id)::uuid IS NULL OR b.product_id = sqlc.narg(product_id)::uuid)
  AND (sqlc.arg(manufacturer)::text = ''
       OR lower(btrim(COALESCE(NULLIF(b.manufacturer_name, ''), p.manufacturer, ''))) = lower(btrim(sqlc.arg(manufacturer)::text)))
  AND (sqlc.narg(schedule_id)::uuid IS NULL OR p.drug_schedule_class_id = sqlc.narg(schedule_id)::uuid)
  AND (sqlc.narg(expiry_from)::date IS NULL OR b.expiry_date >= sqlc.narg(expiry_from)::date)
  AND (sqlc.narg(expiry_to)::date IS NULL OR b.expiry_date <= sqlc.narg(expiry_to)::date)
ORDER BY lower(p.name), p.id, b.expiry_date NULLS LAST, b.id;
