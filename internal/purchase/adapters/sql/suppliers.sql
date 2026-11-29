-- Purchase module — supplier queries. Tenant scoping is enforced by RLS (the adapter binds
-- app.tenant_id via the transactor) and by the explicit tenant_id predicate on lists.

-- name: InsertSupplier :exec
INSERT INTO purchase.suppliers (
    id, tenant_id, name, kind, gstin, pan, state_code, address, phone, email,
    payment_terms_days, msme_udyam, msme_category, drug_licence, mfg_licence,
    is_active, version, created_at, updated_at, created_by_membership_id
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10,
    $11, $12, $13, $14, $15,
    $16, $17, $18, $19, $20
);

-- name: GetSupplierByID :one
SELECT id, tenant_id, name, kind, gstin, pan, state_code, address, phone, email,
       payment_terms_days, msme_udyam, msme_category, drug_licence, mfg_licence,
       is_active, version, created_at, updated_at, created_by_membership_id
FROM   purchase.suppliers
WHERE  id = $1;

-- name: GetSupplierByIDForUpdate :one
SELECT id, tenant_id, name, kind, gstin, pan, state_code, address, phone, email,
       payment_terms_days, msme_udyam, msme_category, drug_licence, mfg_licence,
       is_active, version, created_at, updated_at, created_by_membership_id
FROM   purchase.suppliers
WHERE  id = $1
FOR UPDATE;

-- name: UpdateSupplier :exec
UPDATE purchase.suppliers SET
    name = $2, kind = $3, gstin = $4, pan = $5, state_code = $6, address = $7, phone = $8, email = $9,
    payment_terms_days = $10, msme_udyam = $11, msme_category = $12, drug_licence = $13, mfg_licence = $14,
    is_active = $15, version = $16, updated_at = $17
WHERE id = $1;

-- name: ListSuppliersPage :many
-- The supplier list, newest first, keyset on (created_at, id) DESC (ADR 0038). active_filter '' = all,
-- 'active' or 'inactive'; kind '' = every kind.
SELECT id, name, kind, gstin, state_code, phone, payment_terms_days, msme_category, is_active, created_at
FROM   purchase.suppliers
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('active_filter')::text = '' OR is_active = (sqlc.arg('active_filter')::text = 'active'))
AND    (sqlc.arg('kind')::text = '' OR kind = sqlc.arg('kind'))
AND    (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListSupplierOptions :many
-- The pickers: every supplier by name, active ones first. Bounded by the company's supplier list.
SELECT id, name, kind, state_code, is_active
FROM   purchase.suppliers
WHERE  tenant_id = sqlc.arg('tenant_id')
ORDER  BY is_active DESC, lower(name), id
LIMIT  sqlc.arg('row_limit');

-- name: SupplierNames :many
SELECT id, name
FROM   purchase.suppliers
WHERE  id = ANY(sqlc.arg('ids')::uuid[]);
