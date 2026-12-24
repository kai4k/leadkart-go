-- x+y free quantity schemes (migration 20261231900007).

-- name: InsertScheme :exec
INSERT INTO orders.schemes (
    id, tenant_id, name, product_id, sku, product_name, buy_quantity, free_quantity, applies_to,
    valid_from, valid_to, status, version, created_by_membership_id, created_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15);

-- name: GetSchemeForUpdate :one
SELECT id, tenant_id, name, product_id, sku, product_name, buy_quantity, free_quantity, applies_to, valid_from, valid_to, status, version, customers_version, created_by_membership_id, created_at, updated_by_membership_id, updated_at
FROM orders.schemes WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') FOR UPDATE;

-- name: ListSchemesByIDs :many
SELECT id, tenant_id, name, product_id, sku, product_name, buy_quantity, free_quantity, applies_to, valid_from, valid_to, status, version, customers_version, created_by_membership_id, created_at, updated_by_membership_id, updated_at
FROM orders.schemes WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::uuid[]);

-- name: UpdateScheme :exec
UPDATE orders.schemes
SET    name = sqlc.arg('name'), applies_to = sqlc.arg('applies_to'), valid_to = sqlc.narg('valid_to'),
       status = sqlc.arg('status'), version = sqlc.arg('version'), customers_version = sqlc.arg('customers_version'),
       updated_by_membership_id = sqlc.arg('updated_by_membership_id'), updated_at = sqlc.arg('updated_at')
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: InsertSchemeCustomers :exec
INSERT INTO orders.scheme_customers (tenant_id, scheme_id, customers_version, customer_lead_id)
SELECT sqlc.arg('tenant_id'), sqlc.arg('scheme_id'), sqlc.arg('customers_version'), unnest(sqlc.arg('customer_lead_ids')::uuid[]);

-- name: ListSchemeCustomers :many
-- The current customer lists of the given schemes.
SELECT c.scheme_id, c.customer_lead_id
FROM   orders.schemes s
JOIN   orders.scheme_customers c
  ON   c.tenant_id = s.tenant_id AND c.scheme_id = s.id AND c.customers_version = s.customers_version
WHERE  s.tenant_id = sqlc.arg('tenant_id') AND s.id = ANY(sqlc.arg('ids')::uuid[])
ORDER  BY c.scheme_id, c.customer_lead_id;

-- name: ListSchemesPage :many
-- Newest first after the cursor (created_at, id). The status filter is the display status on 'today';
-- name_prefix is already LIKE-escaped and lower case.
SELECT sqlc.embed(s),
       (SELECT count(*) FROM orders.scheme_customers c
         WHERE c.tenant_id = s.tenant_id AND c.scheme_id = s.id AND c.customers_version = s.customers_version)::int AS customer_count
FROM   orders.schemes s
WHERE  s.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('product_id')::uuid IS NULL OR s.product_id = sqlc.narg('product_id')::uuid)
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR EXISTS (
         SELECT 1 FROM orders.scheme_customers c
          WHERE c.tenant_id = s.tenant_id AND c.scheme_id = s.id AND c.customers_version = s.customers_version
            AND c.customer_lead_id = sqlc.narg('customer_lead_id')::uuid))
AND    lower(s.name) LIKE sqlc.arg('name_prefix')::text || '%'
AND    CASE sqlc.arg('status')::text
         WHEN '' THEN true
         WHEN 'inactive' THEN s.status = 'inactive'
         WHEN 'upcoming' THEN s.status = 'active' AND s.valid_from > sqlc.arg('today')::date
         WHEN 'expired'  THEN s.status = 'active' AND s.valid_to < sqlc.arg('today')::date
         ELSE s.status = 'active' AND s.valid_from <= sqlc.arg('today')::date
              AND (s.valid_to IS NULL OR s.valid_to >= sqlc.arg('today')::date)
       END
AND    (s.created_at, s.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY s.created_at DESC, s.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListApplicableSchemes :many
-- The running schemes of the products on a business day that the customer gets.
SELECT s.id, s.tenant_id, s.name, s.product_id, s.sku, s.product_name, s.buy_quantity, s.free_quantity, s.applies_to, s.valid_from, s.valid_to, s.status, s.version, s.customers_version, s.created_by_membership_id, s.created_at, s.updated_by_membership_id, s.updated_at
FROM   orders.schemes s
WHERE  s.tenant_id = sqlc.arg('tenant_id') AND s.product_id = ANY(sqlc.arg('product_ids')::uuid[])
AND    s.status = 'active' AND s.valid_from <= sqlc.arg('on_day')::date
AND    (s.valid_to IS NULL OR s.valid_to >= sqlc.arg('on_day')::date)
AND    (s.applies_to = 'all' OR EXISTS (
         SELECT 1 FROM orders.scheme_customers c
          WHERE c.tenant_id = s.tenant_id AND c.scheme_id = s.id AND c.customers_version = s.customers_version
            AND c.customer_lead_id = sqlc.arg('customer_lead_id')))
ORDER  BY s.product_id, s.applies_to DESC, (s.free_quantity::numeric / s.buy_quantity) DESC, s.created_at, s.id;
