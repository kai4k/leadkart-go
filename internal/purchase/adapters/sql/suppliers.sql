-- Purchase module — supplier queries. Tenant scoping is enforced by RLS (the adapter binds
-- app.tenant_id via the transactor) and by the explicit tenant_id predicate on lists.

-- name: InsertSupplier :exec
INSERT INTO purchase.suppliers (
    id, tenant_id, name, kind, gstin, pan, state_code, address, phone, email,
    payment_terms_days, msme_udyam, msme_category, drug_licence, mfg_licence,
    is_active, version, created_at, updated_at, created_by_membership_id, operator_person_id
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10,
    $11, $12, $13, $14, $15,
    $16, $17, $18, $19, $20, $21
);

-- name: GetSupplierByID :one
SELECT id, tenant_id, name, kind, gstin, pan, state_code, address, phone, email,
       payment_terms_days, msme_udyam, msme_category, drug_licence, mfg_licence,
       is_active, version, created_at, updated_at, created_by_membership_id, name_key, operator_person_id
FROM   purchase.suppliers
WHERE  id = $1;

-- name: GetSupplierByIDForUpdate :one
SELECT id, tenant_id, name, kind, gstin, pan, state_code, address, phone, email,
       payment_terms_days, msme_udyam, msme_category, drug_licence, mfg_licence,
       is_active, version, created_at, updated_at, created_by_membership_id, name_key, operator_person_id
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
-- 'active' or 'inactive'; kind '' = every kind. restrict_ids narrows to ids (the suppliers a search named).
-- missing '' = no filter, else a supplier gap (supplier.GapFields, supplier.Presence): a licence the kind
-- needs and an imported supplier lacks (drug_licence: a manufacturer or a trading supplier; mfg_licence: a
-- manufacturer); the port refuses any other value.
SELECT id, name, kind, gstin, state_code, phone, payment_terms_days, msme_category, is_active, created_at,
       drug_licence, mfg_licence
FROM   purchase.suppliers
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('active_filter')::text = '' OR is_active = (sqlc.arg('active_filter')::text = 'active'))
AND    (sqlc.arg('kind')::text = '' OR kind = sqlc.arg('kind'))
AND    (NOT sqlc.arg('restrict_ids')::boolean OR id = ANY(sqlc.arg('ids')::uuid[]))
AND    CASE sqlc.arg('missing')::text
           WHEN ''             THEN true
           WHEN 'drug_licence' THEN kind IN ('manufacturer', 'supplier') AND drug_licence = ''
           WHEN 'mfg_licence'  THEN kind = 'manufacturer' AND mfg_licence = ''
           ELSE false
       END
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

-- name: SearchSupplierIDsByName :many
-- The suppliers whose name STARTS with the typed text, case-insensitively (the purchase lists' `q`): a
-- range over name_key, lower(btrim(name)) in byte order, [lower(q), lower(q) || U+10FFFF), plain
-- comparisons an index may serve behind row-level security (migration 20261130080003). Served by
-- idx_purchase_suppliers_tenant_name_key. The caller never sends an empty prefix.
SELECT id
FROM   purchase.suppliers
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  name_key >= lower(sqlc.arg('name_prefix')::text)
  AND  name_key <  (lower(sqlc.arg('name_prefix')::text) || chr(1114111))
ORDER  BY name_key, id
LIMIT  sqlc.arg('row_limit')::int;

-- name: SupplierNames :many
SELECT id, name
FROM   purchase.suppliers
WHERE  id = ANY(sqlc.arg('ids')::uuid[]);

-- name: ListSupplierFactsByIDs :many
-- The maker facts of the given suppliers (the workbook importer's products and batches, through the
-- SupplierFacts bridge): who a manufacturer key resolved to, its name and manufacturing licence (empty when
-- it has none). Bounded by the ids asked (one chunk's keys).
SELECT id, name, mfg_licence
FROM   purchase.suppliers
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id = ANY(sqlc.arg('ids')::uuid[]);

-- name: ListSupplierFactsByNames :many
-- The suppliers whose name equals one of the names asked, as the purchase list compares names: trimmed
-- and lower-cased (name_key), each row naming the name it matched as asked. A name two suppliers share
-- answers both; the caller resolves only a name with one match. Served by
-- idx_purchase_suppliers_tenant_name_key; bounded by the names asked (one chunk's cells).
SELECT n.asked::text AS asked, s.id, s.name, s.mfg_licence
FROM   unnest(sqlc.arg('names')::text[]) AS n(asked)
JOIN   purchase.suppliers s ON s.tenant_id = sqlc.arg('tenant_id') AND s.name_key = lower(btrim(n.asked));
