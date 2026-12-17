-- CrmLead queries — crm.crm_leads is RLS+FORCE per ADR 0006 +
-- migration 20260602000001. Reads/writes flow through RLS: only the
-- current tenant's rows are visible unless app.is_platform=true.
--
-- Slice 1 surfaces:
--   InsertCrmLead          → repo Add path (subscriber + hand-entered leads)
--   InsertCrmLeads         → repo AddMany path (a workbook import chunk of customers)
--   GetCrmLeadByID         → repo GetByID + UpdateByID load path
--   GetCrmLeadByPurchaseID → subscriber idempotency check (ADR 0060
--                             natural-key idempotency)
--   UpdateCrmLead          → repo UpdateByID persist path; writes the
--                             mutable columns (stage, temperature,
--                             assignee, lifecycle terminals)
--   ListCrmLeadsPage       → cursor-paginated list per ADR 0038. Filter
--                             columns merged inline; null/empty filters
--                             short-circuit via IS NULL checks.

-- name: InsertCrmLead :exec
INSERT INTO crm.crm_leads (
    id, tenant_id, source_purchase_id, source_platform_lead_id,
    stage, temperature,
    contact_name, phone_e164, city, district, state_code, pincode,
    business_type, medicine_system, order_value, buy_timeline,
    has_drug_licence, has_gst, gst_verified,
    product_ranges, dosage_forms, extra_profile,
    assignee_membership_id, assigned_at,
    converted_at, converted_by_membership_id,
    lost_at, lost_by_membership_id, lost_reason,
    created_at, created_by_membership_id,
    assignment_version,
    gstin, address_line1, address_line2, drug_licence_numbers, contact_person, import_id, operator_person_id, source_key
) VALUES (
    $1, $2, $3, $4,
    $5, $6,
    $7, $8, $9, $10, $11, $12,
    $13, $14, $15, $16,
    $17, $18, $19,
    $20, $21, $22,
    $23, $24,
    $25, $26,
    $27, $28, $29,
    $30, $31,
    $32,
    $33, $34, $35, $36, $37, $38, $39, $40
);

-- name: GetCrmLeadByID :one
SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
       stage, temperature,
       contact_name, phone_e164, city, district, pincode,
       business_type, medicine_system, order_value, buy_timeline,
       has_drug_licence, has_gst, gst_verified,
       product_ranges, dosage_forms, extra_profile,
       assignee_membership_id, assigned_at,
       converted_at, converted_by_membership_id,
       lost_at, lost_by_membership_id, lost_reason,
       created_at, created_by_membership_id, assignment_version,
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code,
       gstin, address_line1, address_line2, drug_licence_numbers, contact_person, import_id, operator_person_id, source_key,
       pending_owner_mobile, pending_owner_email,
       last_contacted_at, next_follow_up_at, phone_key, city_key, gstin_key, temperature_rank
FROM   crm.crm_leads
WHERE  id = $1;

-- name: GetCrmLeadByIDForUpdate :one
-- UpdateByID load path: locks the row until the transaction ends, so a scope
-- check made on the loaded lead cannot be overtaken by a concurrent reassignment.
SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
       stage, temperature,
       contact_name, phone_e164, city, district, pincode,
       business_type, medicine_system, order_value, buy_timeline,
       has_drug_licence, has_gst, gst_verified,
       product_ranges, dosage_forms, extra_profile,
       assignee_membership_id, assigned_at,
       converted_at, converted_by_membership_id,
       lost_at, lost_by_membership_id, lost_reason,
       created_at, created_by_membership_id, assignment_version,
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code,
       gstin, address_line1, address_line2, drug_licence_numbers, contact_person, import_id, operator_person_id, source_key,
       pending_owner_mobile, pending_owner_email,
       last_contacted_at, next_follow_up_at, phone_key, city_key, gstin_key, temperature_rank
FROM   crm.crm_leads
WHERE  id = $1
FOR UPDATE;

-- name: GetCrmLeadByPurchaseID :one
-- Subscriber idempotency lookup. NULL inputs are not valid here — the
-- subscriber's command short-circuits before the call when PurchaseID
-- is empty.
SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
       stage, temperature,
       contact_name, phone_e164, city, district, pincode,
       business_type, medicine_system, order_value, buy_timeline,
       has_drug_licence, has_gst, gst_verified,
       product_ranges, dosage_forms, extra_profile,
       assignee_membership_id, assigned_at,
       converted_at, converted_by_membership_id,
       lost_at, lost_by_membership_id, lost_reason,
       created_at, created_by_membership_id, assignment_version,
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code,
       gstin, address_line1, address_line2, drug_licence_numbers, contact_person, import_id, operator_person_id, source_key,
       pending_owner_mobile, pending_owner_email,
       last_contacted_at, next_follow_up_at, phone_key, city_key, gstin_key, temperature_rank
FROM   crm.crm_leads
WHERE  source_purchase_id = $1;

-- name: UpdateCrmLead :exec
-- Persists the mutable CrmLead state. tenant_id + source_* + created_at
-- + created_by_membership_id are aggregate-immutable; this query
-- intentionally does NOT write them.
UPDATE crm.crm_leads
SET    stage                      = $2,
       temperature                = $3,
       assignee_membership_id     = $4,
       assigned_at                = $5,
       converted_at               = $6,
       converted_by_membership_id = $7,
       lost_at                    = $8,
       lost_by_membership_id      = $9,
       lost_reason                = $10,
       extra_profile              = $11,
       contact_name               = $12,
       phone_e164                 = $13,
       city                       = $14,
       district                   = $15,
       state_code                 = $16,
       pincode                    = $17,
       business_type              = $18,
       medicine_system            = $19,
       order_value                = $20,
       buy_timeline               = $21,
       has_drug_licence           = $22,
       has_gst                    = $23,
       gst_verified               = $24,
       product_ranges             = $25,
       dosage_forms               = $26,
       assignment_version         = $27,
       profile_updated_at         = $28,
       profile_updated_by_membership_id = $29,
       gstin                      = $30,
       address_line1              = $31,
       address_line2              = $32,
       drug_licence_numbers       = $33,
       contact_person             = $34,
       pending_owner_mobile       = $35,
       pending_owner_email        = $36
WHERE  id = $1;

-- name: ListLeadContactsByIDs :many
-- The contact of each lead of a page of orders, quotations or consignment notes, or of a Home (LB-7,
-- RW2-2, RG2-M8: the one batched lead read), in one read: one probe of the key per asked lead (`ld.id
-- = x.id LIMIT 1`, exact: id is the key), the company checked outside the probe. Written as
-- `tenant_id = $1 AND id = ANY($2)`, a generic plan priced the company at 1 / n_distinct(tenant_id) of
-- the table (about one lead beside a long tail of small companies) and walked the company's leads
-- through idx_crm_leads_tenant_stage_created with the ids as an index filter (lane CR). The asked ids
-- are taken once each, as `id = ANY` took them; an unknown or another company's id answers nothing.
SELECT l.id, l.contact_name, l.city, l.phone_e164
FROM   (SELECT DISTINCT unnest(sqlc.arg('lead_ids')::uuid[]) AS id) x
CROSS  JOIN LATERAL (SELECT ld.id, ld.tenant_id, ld.contact_name, ld.city, ld.phone_e164
                     FROM   crm.crm_leads ld
                     WHERE  ld.id = x.id
                     LIMIT  1) l
WHERE  l.tenant_id = sqlc.arg('tenant_id')::uuid;


-- name: GetLeadAddressFacts :many
-- What a dispatch needs of a customer lead's address (workbook importer: an imported customer may
-- have neither): its name, and whether it has an address line and a pincode, by the rule of the
-- lead's own gaps (crmlead.MissingFields). A primary-key lookup; no row for a lead the company does
-- not have.
SELECT contact_name,
       (COALESCE(address_line1, '') <> '')::boolean AS has_address,
       (COALESCE(pincode, '') <> '')::boolean       AS has_pincode
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  id = $2;

-- name: SearchLeadIDsByName :many
-- Leads whose name STARTS with the typed text, case-insensitively, returning ids only (LB-10). A range
-- over the stored key lower(btrim(contact_name)), [lower(q), lower(q) || U+10FFFF): both bounds are
-- lower-cased here, by the same lower() as the key (migration 20261127200002), and the key is
-- COLLATE "C" (byte order), so the range is exactly "starts with q". Two plain comparisons of the
-- column against parameter expressions, which Postgres lets an index serve behind row-level security
-- (see migration 20261126100033) and which plan the same as parameters. The caller never sends an
-- empty q (that range would be every lead). Served by idx_crm_leads_tenant_name_key.
SELECT id
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  contact_name_key >= lower(sqlc.arg('name_prefix')::text)
  AND  contact_name_key <  (lower(sqlc.arg('name_prefix')::text) || chr(1114111))
ORDER  BY contact_name_key, id
LIMIT  sqlc.arg('row_limit')::int;

-- name: SearchLeadIDsByNameAssignedTo :many
-- SearchLeadIDsByName inside a restricted lead scope (own or team, RG2-I1): only the leads assigned to
-- one of the scope's members. The scope is applied here, not after, so the caller's cap counts only
-- the leads they may see. Served by idx_crm_leads_tenant_assignee_name_key, one walk per member (each
-- asked member once, as `= ANY` took them): the company, the member, then the same name-key range, so
-- the read touches only in-scope matches. Written as one `assignee_membership_id = ANY($2)` read, a
-- generic plan priced the company at 1 / n_distinct(tenant_id) of the table (about one lead beside a
-- long tail of small companies) and walked the company's whole name range through
-- idx_crm_leads_tenant_name_key, the members a filter (lane CR). Each member's walk is in name order,
-- the order its index gives: without it, a generic plan priced every (tenant, assignee) index at one
-- row and took the smallest, idx_crm_leads_tenant_assignee, a walk of the member's whole book. Which
-- of more than row_limit matches come back was never fixed (no ORDER BY outside), and is not now.
SELECT l.id
FROM   (SELECT DISTINCT unnest(sqlc.arg('assignees')::uuid[]) AS id) m
CROSS  JOIN LATERAL (SELECT ld.id
                     FROM   crm.crm_leads ld
                     WHERE  ld.tenant_id = sqlc.arg('tenant_id')::uuid
                       AND  ld.assignee_membership_id = m.id
                       AND  ld.contact_name_key >= lower(sqlc.arg('name_prefix')::text)
                       AND  ld.contact_name_key <  (lower(sqlc.arg('name_prefix')::text) || chr(1114111))
                     ORDER  BY ld.contact_name_key
                     LIMIT  sqlc.arg('row_limit')::int) l
LIMIT  sqlc.arg('row_limit')::int;


-- name: FindLeadHoldingPhone :one
-- The company's lead that already holds a phone, the oldest first, other than `except` (the lead being
-- edited; NULL when creating). Served by idx_crm_leads_tenant_phone.
SELECT id, assignee_membership_id
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  phone_e164 = sqlc.arg('phone')::text
  AND  (sqlc.narg('except')::uuid IS NULL OR id <> sqlc.narg('except')::uuid)
ORDER  BY created_at, id
LIMIT  1;

-- name: ListLeadsHoldingPhones :many
-- For each of the phones some lead of the company holds, the oldest such lead (purchased leads included):
-- the workbook import's pre-check, one statement for a chunk. Served by idx_crm_leads_tenant_phone.
SELECT DISTINCT ON (phone_e164) phone_e164::text AS phone, id
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  phone_e164 = ANY(sqlc.arg('phones')::text[])
ORDER  BY phone_e164, created_at, id;

-- name: CountCrmLeadsByStageForAssignee :many
-- The handover summary (ADR 0076 section 5.2): what one member holds, by stage.
SELECT stage, count(*)::bigint AS leads
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  assignee_membership_id = $2
GROUP  BY stage;

-- name: ListMembersHoldingLeads :many
-- Which of the members are the assignee of at least one lead: one probe of the
-- (tenant, assignee, name key) index per member, never a walk of the leads.
SELECT m.id::uuid AS membership_id
FROM   unnest(sqlc.arg('member_ids')::uuid[]) AS m(id)
WHERE  EXISTS (
    SELECT 1 FROM crm.crm_leads l
    WHERE  l.tenant_id = sqlc.arg('tenant_id')
      AND  l.assignee_membership_id = m.id);

-- name: CountPendingRemindersOnLeadsOf :one
-- Pending reminders on the leads one member holds, whoever each reminds.
SELECT count(*)::bigint
FROM   crm.reminders r
JOIN   crm.crm_leads l ON l.id = r.lead_id
WHERE  r.tenant_id = $1
  AND  r.state = 'pending'
  AND  l.assignee_membership_id = $2;

-- name: ListCrmLeadsPage :many
-- Cursor (keyset) pagination on (created_at, id) DESC per ADR 0038.
-- Composite filter columns supplied as nullable params — pass NULL /
-- empty to disable a given filter.
--
-- LIMIT is $page_size + 1 (peek-one-extra) — adapter strips the extra
-- row + sets HasMore based on the returned row count.
--
-- pg_trgm name search uses ILIKE so the GIN trgm index lights up
-- naturally; the adapter wraps the user-supplied query in `%pat%`.
--
-- ?missing= and ?source=imported read ListCustomerCrmLeadsPage (the customers' own partial index).
SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
       stage, temperature,
       contact_name, phone_e164, city, district, pincode,
       business_type, medicine_system, order_value, buy_timeline,
       has_drug_licence, has_gst, gst_verified,
       product_ranges, dosage_forms, extra_profile,
       assignee_membership_id, assigned_at,
       converted_at, converted_by_membership_id,
       lost_at, lost_by_membership_id, lost_reason,
       created_at, created_by_membership_id, assignment_version,
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code,
       gstin, address_line1, address_line2, drug_licence_numbers, contact_person, import_id, operator_person_id, source_key,
       pending_owner_mobile, pending_owner_email,
       last_contacted_at, next_follow_up_at, phone_key, city_key, gstin_key, temperature_rank
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  (sqlc.narg('stage')::text IS NULL OR stage = sqlc.narg('stage')::text)
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperature')::text IS NULL OR temperature = sqlc.narg('temperature')::text)
  AND  (sqlc.narg('assignee')::uuid IS NULL OR assignee_membership_id = sqlc.narg('assignee')::uuid)
  AND  (sqlc.narg('self_assignees')::uuid[] IS NULL
        OR assignee_membership_id = ANY(sqlc.narg('self_assignees')::uuid[])
        OR (sqlc.arg('self_unassigned')::bool AND assignee_membership_id IS NULL))
  AND  (sqlc.narg('assignee_in')::uuid[] IS NULL OR assignee_membership_id = ANY(sqlc.narg('assignee_in')::uuid[]))
  AND  (sqlc.narg('city')::text IS NULL OR city = sqlc.narg('city')::text)
  AND  (sqlc.narg('pincode')::text IS NULL OR pincode = sqlc.narg('pincode')::text)
  AND  (sqlc.narg('business_type')::text IS NULL OR business_type = sqlc.narg('business_type')::text)
  AND  (sqlc.narg('medicine_system')::text IS NULL OR medicine_system = sqlc.narg('medicine_system')::text)
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (NOT sqlc.arg('purchased_only')::bool OR source_purchase_id IS NOT NULL)
  AND  (sqlc.narg('cursor_created_at')::timestamptz IS NULL OR
        (created_at, id) < (sqlc.narg('cursor_created_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCustomerCrmLeadsPage :many
-- The customers (kind customer: a lead at stage converted, preflight M13) of ?missing= (the customers
-- without a phone, pincode, address (address_line1) or state, crmlead.GapFields) and of
-- ?source=imported (the customers a workbook import brought; every imported lead lands converted, and
-- converted is terminal). A statement of its own so `stage = 'converted'` is a literal and the partial
-- index idx_crm_leads_tenant_customers_created serves it under a generic plan too: inside
-- ListCrmLeadsPage both were switches no index can serve, and a page of old customers under many newer
-- prospects walked the whole company (RG2-M14 class). Otherwise the same filters, keyset and order as
-- ListCrmLeadsPage. The adapter routes the pool and ?source=manual to their own statements first.
SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
       stage, temperature,
       contact_name, phone_e164, city, district, pincode,
       business_type, medicine_system, order_value, buy_timeline,
       has_drug_licence, has_gst, gst_verified,
       product_ranges, dosage_forms, extra_profile,
       assignee_membership_id, assigned_at,
       converted_at, converted_by_membership_id,
       lost_at, lost_by_membership_id, lost_reason,
       created_at, created_by_membership_id, assignment_version,
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code,
       gstin, address_line1, address_line2, drug_licence_numbers, contact_person, import_id, operator_person_id, source_key,
       pending_owner_mobile, pending_owner_email,
       last_contacted_at, next_follow_up_at, phone_key, city_key, gstin_key, temperature_rank
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  stage = 'converted'
  AND  (sqlc.narg('stage')::text IS NULL OR stage = sqlc.narg('stage')::text)
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperature')::text IS NULL OR temperature = sqlc.narg('temperature')::text)
  AND  (sqlc.narg('assignee')::uuid IS NULL OR assignee_membership_id = sqlc.narg('assignee')::uuid)
  AND  (sqlc.narg('self_assignees')::uuid[] IS NULL
        OR assignee_membership_id = ANY(sqlc.narg('self_assignees')::uuid[])
        OR (sqlc.arg('self_unassigned')::bool AND assignee_membership_id IS NULL))
  AND  (sqlc.narg('assignee_in')::uuid[] IS NULL OR assignee_membership_id = ANY(sqlc.narg('assignee_in')::uuid[]))
  AND  (sqlc.narg('city')::text IS NULL OR city = sqlc.narg('city')::text)
  AND  (sqlc.narg('pincode')::text IS NULL OR pincode = sqlc.narg('pincode')::text)
  AND  (sqlc.narg('business_type')::text IS NULL OR business_type = sqlc.narg('business_type')::text)
  AND  (sqlc.narg('medicine_system')::text IS NULL OR medicine_system = sqlc.narg('medicine_system')::text)
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (NOT sqlc.arg('purchased_only')::bool OR source_purchase_id IS NOT NULL)
  AND  (NOT sqlc.arg('imported_only')::bool OR import_id IS NOT NULL)
  AND  CASE sqlc.arg('missing')::text
           WHEN ''           THEN true
           WHEN 'phone'      THEN phone_e164 IS NULL
           WHEN 'pincode'    THEN pincode = ''
           WHEN 'address'    THEN address_line1 IS NULL
           WHEN 'state_code' THEN state_code IS NULL
           WHEN 'owner'      THEN assignee_membership_id IS NULL
           ELSE false
       END
  AND  (sqlc.narg('cursor_created_at')::timestamptz IS NULL OR
        (created_at, id) < (sqlc.narg('cursor_created_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListManualCrmLeadsPage :many
-- ?source=manual (LB-2, RG2-M14): the leads typed in by hand, a small slice of a company that buys its
-- leads. A statement of its own so `source_purchase_id IS NULL` is a literal and the partial index
-- idx_crm_leads_tenant_manual_created serves it under a generic plan too; inside ListCrmLeadsPage the
-- source could only be a switch no index can serve, and a page walked the whole company. Otherwise the
-- same filters, keyset and order as ListCrmLeadsPage. (?source=purchased stays in ListCrmLeadsPage:
-- purchased leads are the bulk of a company, so its keyset walk fills a page at once.)
SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
       stage, temperature,
       contact_name, phone_e164, city, district, pincode,
       business_type, medicine_system, order_value, buy_timeline,
       has_drug_licence, has_gst, gst_verified,
       product_ranges, dosage_forms, extra_profile,
       assignee_membership_id, assigned_at,
       converted_at, converted_by_membership_id,
       lost_at, lost_by_membership_id, lost_reason,
       created_at, created_by_membership_id, assignment_version,
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code,
       gstin, address_line1, address_line2, drug_licence_numbers, contact_person, import_id, operator_person_id, source_key,
       pending_owner_mobile, pending_owner_email,
       last_contacted_at, next_follow_up_at, phone_key, city_key, gstin_key, temperature_rank
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  source_purchase_id IS NULL
  AND  import_id IS NULL
  AND  (sqlc.narg('stage')::text IS NULL OR stage = sqlc.narg('stage')::text)
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperature')::text IS NULL OR temperature = sqlc.narg('temperature')::text)
  AND  (sqlc.narg('assignee')::uuid IS NULL OR assignee_membership_id = sqlc.narg('assignee')::uuid)
  AND  (sqlc.narg('self_assignees')::uuid[] IS NULL
        OR assignee_membership_id = ANY(sqlc.narg('self_assignees')::uuid[])
        OR (sqlc.arg('self_unassigned')::bool AND assignee_membership_id IS NULL))
  AND  (sqlc.narg('assignee_in')::uuid[] IS NULL OR assignee_membership_id = ANY(sqlc.narg('assignee_in')::uuid[]))
  AND  (sqlc.narg('city')::text IS NULL OR city = sqlc.narg('city')::text)
  AND  (sqlc.narg('pincode')::text IS NULL OR pincode = sqlc.narg('pincode')::text)
  AND  (sqlc.narg('business_type')::text IS NULL OR business_type = sqlc.narg('business_type')::text)
  AND  (sqlc.narg('medicine_system')::text IS NULL OR medicine_system = sqlc.narg('medicine_system')::text)
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  CASE sqlc.arg('missing')::text
           WHEN ''           THEN true
           WHEN 'phone'      THEN stage = 'converted' AND phone_e164 IS NULL
           WHEN 'pincode'    THEN stage = 'converted' AND pincode = ''
           WHEN 'address'    THEN stage = 'converted' AND address_line1 IS NULL
           WHEN 'state_code' THEN stage = 'converted' AND state_code IS NULL
           WHEN 'owner'      THEN stage = 'converted' AND assignee_membership_id IS NULL
           ELSE false
       END
  AND  (sqlc.narg('cursor_created_at')::timestamptz IS NULL OR
        (created_at, id) < (sqlc.narg('cursor_created_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListUnassignedCrmLeadsPage :many
-- The pool (LB-1): leads with no assignee, newest first, keyset on (created_at, id) DESC. A statement
-- of its own because the predicate must be a literal for the partial index
-- idx_crm_leads_tenant_unassigned_created to serve it under a generic plan too; behind a
-- "$n OR assignee IS NULL" switch only a custom plan could. The assignee filters are absent: the pool
-- is who holds no lead, so they cannot apply (the port refuses the combination).
SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
       stage, temperature,
       contact_name, phone_e164, city, district, pincode,
       business_type, medicine_system, order_value, buy_timeline,
       has_drug_licence, has_gst, gst_verified,
       product_ranges, dosage_forms, extra_profile,
       assignee_membership_id, assigned_at,
       converted_at, converted_by_membership_id,
       lost_at, lost_by_membership_id, lost_reason,
       created_at, created_by_membership_id, assignment_version,
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code,
       gstin, address_line1, address_line2, drug_licence_numbers, contact_person, import_id, operator_person_id, source_key,
       pending_owner_mobile, pending_owner_email,
       last_contacted_at, next_follow_up_at, phone_key, city_key, gstin_key, temperature_rank
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  assignee_membership_id IS NULL
  AND  (sqlc.narg('stage')::text IS NULL OR stage = sqlc.narg('stage')::text)
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperature')::text IS NULL OR temperature = sqlc.narg('temperature')::text)
  AND  (sqlc.narg('city')::text IS NULL OR city = sqlc.narg('city')::text)
  AND  (sqlc.narg('pincode')::text IS NULL OR pincode = sqlc.narg('pincode')::text)
  AND  (sqlc.narg('business_type')::text IS NULL OR business_type = sqlc.narg('business_type')::text)
  AND  (sqlc.narg('medicine_system')::text IS NULL OR medicine_system = sqlc.narg('medicine_system')::text)
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (NOT sqlc.arg('purchased_only')::bool OR source_purchase_id IS NOT NULL)
  AND  (NOT sqlc.arg('imported_only')::bool OR import_id IS NOT NULL)
  AND  (NOT sqlc.arg('manual_only')::bool OR (source_purchase_id IS NULL AND import_id IS NULL))
  AND  CASE sqlc.arg('missing')::text
           WHEN ''           THEN true
           WHEN 'phone'      THEN stage = 'converted' AND phone_e164 IS NULL
           WHEN 'pincode'    THEN stage = 'converted' AND pincode = ''
           WHEN 'address'    THEN stage = 'converted' AND address_line1 IS NULL
           WHEN 'state_code' THEN stage = 'converted' AND state_code IS NULL
           WHEN 'owner'      THEN stage = 'converted' AND assignee_membership_id IS NULL
           ELSE false
       END
  AND  (sqlc.narg('cursor_created_at')::timestamptz IS NULL OR
        (created_at, id) < (sqlc.narg('cursor_created_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListBatchCrmLeadsPage :many
-- "The book X left" (ADR 0077): the leads one handover (or one bulk call) moved, newest first, keyset on
-- (created_at, id) DESC. A statement of its own: the batch is a mandatory predicate, so the plan starts
-- from the batch's rows in idx_assignment_history_tenant_batch (an index-only read of lead_id), reads
-- those leads by primary key and sorts the batch, bounded by it and never by the company. The pool
-- (unassigned) cannot combine with a batch (the port refuses it); the source is a switch here because
-- the batch is the small side whichever slice it is.
SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
       stage, temperature,
       contact_name, phone_e164, city, district, pincode,
       business_type, medicine_system, order_value, buy_timeline,
       has_drug_licence, has_gst, gst_verified,
       product_ranges, dosage_forms, extra_profile,
       assignee_membership_id, assigned_at,
       converted_at, converted_by_membership_id,
       lost_at, lost_by_membership_id, lost_reason,
       created_at, created_by_membership_id, assignment_version,
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code,
       gstin, address_line1, address_line2, drug_licence_numbers, contact_person, import_id, operator_person_id, source_key,
       pending_owner_mobile, pending_owner_email,
       last_contacted_at, next_follow_up_at, phone_key, city_key, gstin_key, temperature_rank
FROM   crm.crm_leads l
WHERE  l.tenant_id = $1
  AND  l.id IN (SELECT h.lead_id FROM crm.assignment_history h
              WHERE h.tenant_id = $1 AND h.batch_id = sqlc.arg('batch_id')::uuid)
  AND  (sqlc.narg('stage')::text IS NULL OR stage = sqlc.narg('stage')::text)
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperature')::text IS NULL OR temperature = sqlc.narg('temperature')::text)
  AND  (sqlc.narg('assignee')::uuid IS NULL OR assignee_membership_id = sqlc.narg('assignee')::uuid)
  AND  (sqlc.narg('self_assignees')::uuid[] IS NULL
        OR assignee_membership_id = ANY(sqlc.narg('self_assignees')::uuid[])
        OR (sqlc.arg('self_unassigned')::bool AND assignee_membership_id IS NULL))
  AND  (sqlc.narg('assignee_in')::uuid[] IS NULL OR assignee_membership_id = ANY(sqlc.narg('assignee_in')::uuid[]))
  AND  (sqlc.narg('city')::text IS NULL OR city = sqlc.narg('city')::text)
  AND  (sqlc.narg('pincode')::text IS NULL OR pincode = sqlc.narg('pincode')::text)
  AND  (sqlc.narg('business_type')::text IS NULL OR business_type = sqlc.narg('business_type')::text)
  AND  (sqlc.narg('medicine_system')::text IS NULL OR medicine_system = sqlc.narg('medicine_system')::text)
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (NOT sqlc.arg('purchased_only')::bool OR source_purchase_id IS NOT NULL)
  AND  (NOT sqlc.arg('imported_only')::bool OR import_id IS NOT NULL)
  AND  (NOT sqlc.arg('manual_only')::bool OR (source_purchase_id IS NULL AND import_id IS NULL))
  AND  CASE sqlc.arg('missing')::text
           WHEN ''           THEN true
           WHEN 'phone'      THEN stage = 'converted' AND phone_e164 IS NULL
           WHEN 'pincode'    THEN stage = 'converted' AND pincode = ''
           WHEN 'address'    THEN stage = 'converted' AND address_line1 IS NULL
           WHEN 'state_code' THEN stage = 'converted' AND state_code IS NULL
           WHEN 'owner'      THEN stage = 'converted' AND assignee_membership_id IS NULL
           ELSE false
       END
  AND  (sqlc.narg('cursor_created_at')::timestamptz IS NULL OR
        (created_at, id) < (sqlc.narg('cursor_created_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: InsertCrmLeads :exec
-- The workbook importer's customers (crmlead.NewImported) through CrmLeadRepository.AddMany: one
-- multi-row statement for a chunk of ONE tenant. INSERT ... SELECT FROM unnest, never COPY: COPY FROM is
-- refused on a table with row-level security, and crm_leads has FORCE RLS (ADR 0080). An imported lead
-- carries no events but Registered and, for a customer its import gave to the member it named
-- (lane OW), Assigned: then its assignee, assignment instant and version travel too (NULL for none); a
-- customer still waiting on its owner carries the keys. No product ranges or dosage forms (the repository
-- refuses one that does); its extra profile (PAN, email) travels as JSON text, "{}" for none. A missing optional
-- value travels as the array's neutral element and is stored NULL: '' for the nullable texts (phone,
-- state code, the customer-profile columns), NULL for the uuids and the conversion instant.
-- uq_crm_leads_tenant_manual_phone refuses a phone the company already holds (a present one only).
INSERT INTO crm.crm_leads (
    id, tenant_id, stage, temperature,
    contact_name, phone_e164, city, district, state_code, pincode,
    business_type, medicine_system, order_value, buy_timeline,
    has_drug_licence, has_gst, gst_verified,
    gstin, address_line1, address_line2, drug_licence_numbers, contact_person, extra_profile,
    import_id, source_key, converted_at, converted_by_membership_id,
    created_at, created_by_membership_id, operator_person_id,
    assignee_membership_id, assigned_at, assignment_version, pending_owner_mobile, pending_owner_email,
       last_contacted_at, next_follow_up_at, phone_key, city_key, gstin_key, temperature_rank
)
SELECT u.id, sqlc.arg(tenant_id)::uuid, u.stage, u.temperature,
       u.contact_name, NULLIF(u.phone_e164, ''), u.city, u.district, NULLIF(u.state_code, ''), u.pincode,
       u.business_type, u.medicine_system, u.order_value, u.buy_timeline,
       u.has_drug_licence, u.has_gst, u.gst_verified,
       NULLIF(u.gstin, ''), NULLIF(u.address_line1, ''), NULLIF(u.address_line2, ''),
       NULLIF(u.drug_licence_numbers, ''), NULLIF(u.contact_person, ''), u.extra_profile::jsonb,
       u.import_id, NULLIF(u.source_key, ''), u.converted_at, u.converted_by_membership_id,
       u.created_at, u.created_by_membership_id, u.operator_person_id,
       u.assignee_membership_id, u.assigned_at, u.assignment_version, NULLIF(u.pending_owner_mobile, ''), NULLIF(u.pending_owner_email, '')
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(stages)::text[]) AS stage,
               unnest(sqlc.arg(temperatures)::text[]) AS temperature,
               unnest(sqlc.arg(contact_names)::text[]) AS contact_name,
               unnest(sqlc.arg(phones)::text[]) AS phone_e164,
               unnest(sqlc.arg(cities)::text[]) AS city,
               unnest(sqlc.arg(districts)::text[]) AS district,
               unnest(sqlc.arg(state_codes)::text[]) AS state_code,
               unnest(sqlc.arg(pincodes)::text[]) AS pincode,
               unnest(sqlc.arg(business_types)::text[]) AS business_type,
               unnest(sqlc.arg(medicine_systems)::text[]) AS medicine_system,
               unnest(sqlc.arg(order_values)::text[]) AS order_value,
               unnest(sqlc.arg(buy_timelines)::text[]) AS buy_timeline,
               unnest(sqlc.arg(has_drug_licences)::boolean[]) AS has_drug_licence,
               unnest(sqlc.arg(has_gsts)::boolean[]) AS has_gst,
               unnest(sqlc.arg(gst_verifieds)::boolean[]) AS gst_verified,
               unnest(sqlc.arg(gstins)::text[]) AS gstin,
               unnest(sqlc.arg(address_line1s)::text[]) AS address_line1,
               unnest(sqlc.arg(address_line2s)::text[]) AS address_line2,
               unnest(sqlc.arg(drug_licence_numbers)::text[]) AS drug_licence_numbers,
               unnest(sqlc.arg(contact_persons)::text[]) AS contact_person,
               unnest(sqlc.arg(extra_profiles)::text[]) AS extra_profile,
               unnest(sqlc.arg(import_ids)::uuid[]) AS import_id,
               unnest(sqlc.arg(source_keys)::text[]) AS source_key,
               unnest(sqlc.arg(converted_ats)::timestamptz[]) AS converted_at,
               unnest(sqlc.arg(converted_by_membership_ids)::uuid[]) AS converted_by_membership_id,
               unnest(sqlc.arg(created_ats)::timestamptz[]) AS created_at,
               unnest(sqlc.arg(created_by_membership_ids)::uuid[]) AS created_by_membership_id,
               unnest(sqlc.arg(operator_person_ids)::uuid[]) AS operator_person_id,
               unnest(sqlc.arg(assignee_membership_ids)::uuid[]) AS assignee_membership_id,
               unnest(sqlc.arg(assigned_ats)::timestamptz[]) AS assigned_at,
               unnest(sqlc.arg(assignment_versions)::bigint[]) AS assignment_version,
               unnest(sqlc.arg(pending_owner_mobiles)::text[]) AS pending_owner_mobile,
               unnest(sqlc.arg(pending_owner_emails)::text[]) AS pending_owner_email) AS u;

-- name: ListCrmLeadIDsBySourceKeys :many
-- The keys among `keys` some customer of the company carries as the key an import landed it under (the
-- record is its own claim, design 2026-12-12 §4.2.1), each with its lead id and the import that landed it.
-- Served by uq_crm_leads_source_key.
SELECT source_key::text AS source_key, id, import_id
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  source_key = ANY(sqlc.arg('keys')::text[]);

-- name: GetCrmLeadAssignee :one
-- The current assignee of one lead (NULL when unassigned); no row when the company has no such lead.
SELECT assignee_membership_id
FROM   crm.crm_leads
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  id = sqlc.arg('lead_id');

-- name: GetCrmLeadParty :one
-- What a sale's GST needs of a customer lead: its name and its state code (NULL when none is recorded).
SELECT contact_name, state_code
FROM   crm.crm_leads
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  id = sqlc.arg('lead_id');

-- name: ListCrmLeadIDsAssignedTo :many
-- The leads assigned to any of the members: one probe of the (tenant, assignee) index per member.
SELECT id
FROM   crm.crm_leads
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  assignee_membership_id = ANY(sqlc.arg('member_ids')::uuid[]);

-- name: ListCrmLeadIDsByPendingOwners :many
-- The owner relink (lane OW): the company's customers waiting on one of the member keys, oldest first, at
-- most row_limit of them (the relink works in bounded batches). Served by the two partial indexes.
SELECT id
FROM   crm.crm_leads
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
  AND  (pending_owner_mobile = ANY(sqlc.arg(mobiles)::text[]) OR pending_owner_email = ANY(sqlc.arg(emails)::text[]))
ORDER  BY created_at, id
LIMIT  sqlc.arg(row_limit)::int;

-- name: ListPendingOwnersOfCrmLeads :many
-- The keys the given customers of the tenant still wait on, locked in id order (the relink resolves the
-- owner of exactly the keys it then settles; one lock order with ListCrmLeadsForUpdate, which follows in
-- the same transaction). A customer that waits on nobody is absent. tenant_id is bound on top of RLS.
-- One probe of the key per asked id, the ids sorted and distinct (a LATERAL that locks what it probes:
-- the locks are taken in id order), the company checked outside the probe: as `tenant_id = $1 AND id =
-- ANY($2)` the custom plan read the company's waiting customers through the pending-owner partial
-- indexes beside a long tail of small companies (lane ST).
-- Row security keeps the lock in the company: the probe locks by id alone, and the caller runs in its company's
-- tenant transaction, whose RLS hides another company's row from the probe, so a foreign id is never locked
-- (a platform session, which RLS lets through, would lock it until commit and drop it; none calls this).
SELECT l.id, COALESCE(l.pending_owner_mobile, '')::text AS pending_owner_mobile, COALESCE(l.pending_owner_email, '')::text AS pending_owner_email
FROM   (SELECT DISTINCT unnest(sqlc.arg(ids)::uuid[]) AS id ORDER BY id) x
CROSS  JOIN LATERAL (SELECT ld.id, ld.tenant_id, ld.pending_owner_mobile, ld.pending_owner_email
                     FROM   crm.crm_leads ld
                     WHERE  ld.id = x.id
                       AND  (ld.pending_owner_mobile IS NOT NULL OR ld.pending_owner_email IS NOT NULL)
                     FOR    UPDATE) l
WHERE  l.tenant_id = sqlc.arg(tenant_id)::uuid
ORDER  BY x.id;

-- name: ListCrmLeadsForUpdate :many
-- CrmLeadRepository.UpdateByIDs: the leads, locked in id order (one lock order for every batch writer). tenant_id
-- is bound on top of RLS. One probe of the key per asked id, locked where it is probed, the ids sorted and
-- distinct, the company checked outside the probe (as ListPendingOwnersOfCrmLeads, lane ST).
-- Row security keeps the lock in the company: the probe locks by id alone, and the caller runs in its company's
-- tenant transaction, whose RLS hides another company's row from the probe, so a foreign id is never locked
-- (a platform session, which RLS lets through, would lock it until commit and drop it; none calls this).
SELECT l.*
FROM   (SELECT DISTINCT unnest(sqlc.arg(ids)::uuid[]) AS id ORDER BY id) x
CROSS  JOIN LATERAL (
    SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
           stage, temperature,
           contact_name, phone_e164, city, district, pincode,
           business_type, medicine_system, order_value, buy_timeline,
           has_drug_licence, has_gst, gst_verified,
           product_ranges, dosage_forms, extra_profile,
           assignee_membership_id, assigned_at,
           converted_at, converted_by_membership_id,
           lost_at, lost_by_membership_id, lost_reason,
           created_at, created_by_membership_id, assignment_version,
           profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code,
           gstin, address_line1, address_line2, drug_licence_numbers, contact_person, import_id, operator_person_id, source_key,
           pending_owner_mobile, pending_owner_email,
       last_contacted_at, next_follow_up_at, phone_key, city_key, gstin_key, temperature_rank
    FROM   crm.crm_leads ld
    WHERE  ld.id = x.id
    FOR    UPDATE) l
WHERE  l.tenant_id = sqlc.arg(tenant_id)::uuid
ORDER  BY x.id;

-- name: UpdateCrmLeadOwners :exec
-- CrmLeadRepository.UpdateByIDs: the owner columns of many leads in one statement (the relink changes
-- nothing else: the assignee, when and which version, and the keys still waited on). The rows are locked by
-- ListCrmLeadsForUpdate in the same transaction.
UPDATE crm.crm_leads l
SET    assignee_membership_id = u.assignee_membership_id,
       assigned_at            = u.assigned_at,
       assignment_version     = u.assignment_version,
       pending_owner_mobile   = NULLIF(u.pending_owner_mobile, ''),
       pending_owner_email    = NULLIF(u.pending_owner_email, '')
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(assignee_membership_ids)::uuid[]) AS assignee_membership_id,
               unnest(sqlc.arg(assigned_ats)::timestamptz[]) AS assigned_at,
               unnest(sqlc.arg(assignment_versions)::bigint[]) AS assignment_version,
               unnest(sqlc.arg(pending_owner_mobiles)::text[]) AS pending_owner_mobile,
               unnest(sqlc.arg(pending_owner_emails)::text[]) AS pending_owner_email) AS u
WHERE  l.id = u.id;

-- name: SetLeadLastContacted :exec
-- The projection of the latest call: only ever forward (a call logged out of order, or an import's older
-- calls, never move it back). The one writer of last_contacted_at.
UPDATE crm.crm_leads
SET    last_contacted_at = sqlc.arg('logged_at')::timestamptz
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  id = sqlc.arg('lead_id')::uuid
  AND  (last_contacted_at IS NULL OR last_contacted_at < sqlc.arg('logged_at')::timestamptz);

-- name: RecomputeLeadNextFollowUp :exec
-- The projection of the earliest pending reminder, recomputed from state (never from the event that
-- announced it), so a replay or a reordered event cannot resurrect a reminder that is done. The one writer
-- of next_follow_up_at. Served by idx_crm_reminders_tenant_lead_due.
UPDATE crm.crm_leads l
SET    next_follow_up_at = (SELECT min(r.due_at)
                            FROM   crm.reminders r
                            WHERE  r.tenant_id = sqlc.arg('tenant_id')::uuid
                              AND  r.lead_id = sqlc.arg('lead_id')::uuid
                              AND  r.state = 'pending')
WHERE  l.tenant_id = sqlc.arg('tenant_id')::uuid
  AND  l.id = sqlc.arg('lead_id')::uuid;
