-- Purchase module — supplier queries. Tenant scoping is enforced by RLS (the adapter binds
-- app.tenant_id via the transactor) and by the explicit tenant_id predicate on lists.

-- name: InsertSupplier :exec
INSERT INTO purchase.suppliers (
    id, tenant_id, name, kind, gstin, pan, state_code, address, phone, email,
    payment_terms_days, msme_udyam, msme_category, drug_licence, mfg_licence,
    is_active, version, created_at, updated_at, created_by_membership_id, operator_person_id,
    import_id, source_key
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10,
    $11, $12, $13, $14, $15,
    $16, $17, $18, $19, $20, $21,
    $22, $23
);

-- name: GetSupplierByID :one
SELECT id, tenant_id, name, kind, gstin, pan, state_code, address, phone, email,
       payment_terms_days, msme_udyam, msme_category, drug_licence, mfg_licence,
       is_active, version, created_at, updated_at, created_by_membership_id, name_key, operator_person_id,
       import_id, source_key
FROM   purchase.suppliers
WHERE  id = $1;

-- name: GetSupplierByIDForUpdate :one
-- The row a supplier edit changes, locked FOR NO KEY UPDATE: the edit writes no column a foreign key reads (id; the
-- unique indexes are partial), so a money write's insert naming the supplier (its foreign key's KEY SHARE) never waits
-- for it while it holds the supplier's money lock (supplier_money.sql).
SELECT id, tenant_id, name, kind, gstin, pan, state_code, address, phone, email,
       payment_terms_days, msme_udyam, msme_category, drug_licence, mfg_licence,
       is_active, version, created_at, updated_at, created_by_membership_id, name_key, operator_person_id,
       import_id, source_key
FROM   purchase.suppliers
WHERE  id = $1
FOR NO KEY UPDATE;

-- name: UpdateSupplier :exec
UPDATE purchase.suppliers SET
    name = $2, kind = $3, gstin = $4, pan = $5, state_code = $6, address = $7, phone = $8, email = $9,
    payment_terms_days = $10, msme_udyam = $11, msme_category = $12, drug_licence = $13, mfg_licence = $14,
    is_active = $15, version = $16, updated_at = $17
WHERE id = $1;

-- name: ListSuppliersPage :many
-- The supplier list, newest first, keyset on (created_at, id) DESC (ADR 0038). active_filter '' = all,
-- 'active' or 'inactive'; kind '' = every kind. restrict_ids narrows to ids (the suppliers a search named).
-- missing '' = no filter, else a supplier gap (supplier.GapFields, supplier.Presence): the state an imported
-- supplier came without (state_code ''), or a licence the kind needs and an imported supplier lacks
-- (drug_licence: a manufacturer or a trading supplier; mfg_licence: a manufacturer); the port refuses any
-- other value. Its filters may stay Filters of the walk: suppliers are master data, the read is bounded by the
-- company's supplier count, never by document history (controller ruling, lane PL round 1c).
SELECT id, name, kind, gstin, state_code, phone, payment_terms_days, msme_category, is_active, created_at,
       drug_licence, mfg_licence
FROM   purchase.suppliers
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('active_filter')::text = '' OR is_active = (sqlc.arg('active_filter')::text = 'active'))
AND    (sqlc.arg('kind')::text = '' OR kind = sqlc.arg('kind'))
AND    (NOT sqlc.arg('restrict_ids')::boolean OR id = ANY(sqlc.arg('ids')::uuid[]))
AND    CASE sqlc.arg('missing')::text
           WHEN ''             THEN true
           WHEN 'state'        THEN state_code = ''
           WHEN 'drug_licence' THEN kind IN ('manufacturer', 'supplier') AND drug_licence = ''
           WHEN 'mfg_licence'  THEN kind = 'manufacturer' AND mfg_licence = ''
           ELSE false
       END
AND    (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListSupplierOptions :many
-- The pickers: suppliers whose name starts with the typed text (every one when empty), active ones first.
SELECT id, name, kind, state_code, is_active
FROM   purchase.suppliers
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  starts_with(name_key, lower(sqlc.arg('name_prefix')::text))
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

-- name: InsertSuppliers :exec
-- The workbook importer's suppliers (supplier.NewImported) through SupplierRepository.AddMany: one
-- multi-row statement for a chunk of ONE tenant. INSERT ... SELECT FROM unnest, never COPY: COPY FROM is
-- refused on a table with row-level security (ADR 0080). An imported supplier carries no events. A
-- missing GSTIN or PAN travels as '' and is stored NULL; a missing author as a NULL uuid.
-- uq_purchase_suppliers_live_gstin refuses a second live supplier of a GSTIN.
INSERT INTO purchase.suppliers (
    id, tenant_id, name, kind, gstin, pan, state_code, address, phone, email,
    payment_terms_days, msme_udyam, msme_category, drug_licence, mfg_licence,
    is_active, version, created_at, updated_at, created_by_membership_id, operator_person_id,
    import_id, source_key
)
SELECT u.id, sqlc.arg(tenant_id)::uuid, u.name, u.kind, NULLIF(u.gstin, ''), NULLIF(u.pan, ''), u.state_code,
       u.address, u.phone, u.email, u.payment_terms_days, '', '', u.drug_licence, u.mfg_licence,
       u.is_active, 0, u.created_at, u.created_at, u.created_by_membership_id, u.operator_person_id,
       u.import_id, u.source_key
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(names)::text[]) AS name,
               unnest(sqlc.arg(kinds)::text[]) AS kind,
               unnest(sqlc.arg(gstins)::text[]) AS gstin,
               unnest(sqlc.arg(pans)::text[]) AS pan,
               unnest(sqlc.arg(state_codes)::text[]) AS state_code,
               unnest(sqlc.arg(addresses)::text[]) AS address,
               unnest(sqlc.arg(phones)::text[]) AS phone,
               unnest(sqlc.arg(emails)::text[]) AS email,
               unnest(sqlc.arg(payment_terms_days)::int[]) AS payment_terms_days,
               unnest(sqlc.arg(drug_licences)::text[]) AS drug_licence,
               unnest(sqlc.arg(mfg_licences)::text[]) AS mfg_licence,
               unnest(sqlc.arg(actives)::boolean[]) AS is_active,
               unnest(sqlc.arg(created_ats)::timestamptz[]) AS created_at,
               unnest(sqlc.arg(created_by_membership_ids)::uuid[]) AS created_by_membership_id,
               unnest(sqlc.arg(operator_person_ids)::uuid[]) AS operator_person_id,
               unnest(sqlc.arg(import_ids)::uuid[]) AS import_id,
               unnest(sqlc.arg(source_keys)::text[]) AS source_key) AS u;

-- name: ListLiveSupplierGSTINs :many
-- The live (active) suppliers of the company holding one of the GSTINs: an import's clash check (rule
-- 4). Served by uq_purchase_suppliers_live_gstin (tenant_id, gstin) WHERE gstin IS NOT NULL AND is_active.
SELECT gstin::text AS gstin, id
FROM   purchase.suppliers
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    is_active
AND    gstin IS NOT NULL
AND    gstin = ANY(sqlc.arg('gstins')::text[]);

-- name: ListSupplierFactsByIDs :many
-- The maker facts of the given suppliers (the workbook importer's products and batches, through the
-- SupplierFacts bridge): who a manufacturer key resolved to, its name and manufacturing licence (empty when
-- it has none). Bounded by the ids asked (one chunk's keys).
SELECT id, name, mfg_licence
FROM   purchase.suppliers
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id = ANY(sqlc.arg('ids')::uuid[]);

-- name: ListSupplierTermsByIDs :many
-- The payment terms of the given suppliers (an opening_payables import works a supplier's missing due date
-- out from them). Bounded by the ids asked (one chunk's parties).
SELECT id, payment_terms_days, msme_category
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

-- name: ListSupplierIDsBySourceKeys :many
-- The suppliers of the company that carry one of the keys as the key an import landed them under (rule 3,
-- already_there; design 2026-12-12 §4.2.1). Served by uq_purchase_suppliers_source_key; bounded by the keys
-- asked (one chunk's).
SELECT source_key::text AS source_key, id, import_id
FROM   purchase.suppliers
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    source_key = ANY(sqlc.arg('keys')::text[]);

-- name: ListSupplierFactsBySourceKeys :many
-- The facts of the company's suppliers that carry one of the keys as the key an import landed them under
-- (design 2026-12-12 §4.2.2: another module's import links a supplier by its source key). Served by
-- uq_purchase_suppliers_source_key; bounded by the keys asked (one chunk's cells).
SELECT source_key::text AS source_key, id, name, mfg_licence
FROM   purchase.suppliers
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    source_key = ANY(sqlc.arg('source_keys')::text[]);
