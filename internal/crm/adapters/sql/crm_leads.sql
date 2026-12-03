-- CrmLead queries — crm.crm_leads is RLS+FORCE per ADR 0006 +
-- migration 20260602000001. Reads/writes flow through RLS: only the
-- current tenant's rows are visible unless app.is_platform=true.
--
-- Slice 1 surfaces:
--   InsertCrmLead          → repo Add path (subscriber + future manual import)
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
    assignment_version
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
    $32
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
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code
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
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code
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
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code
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
       profile_updated_by_membership_id = $29
WHERE  id = $1;

-- name: ListLeadContactsByIDs :many
-- The contact of each lead of a page of orders, quotations or consignment notes, or of a Home (LB-7,
-- RW2-2, RG2-M8: the one batched lead read), in one read: primary-key lookups.
SELECT id, contact_name, city, phone_e164
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  id = ANY(sqlc.arg('lead_ids')::uuid[]);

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
-- the leads they may see. Served by idx_crm_leads_tenant_assignee_name_key: the company, then each
-- member, then the same name-key range, so the read touches only in-scope matches.
SELECT id
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  assignee_membership_id = ANY(sqlc.arg('assignees')::uuid[])
  AND  contact_name_key >= lower(sqlc.arg('name_prefix')::text)
  AND  contact_name_key <  (lower(sqlc.arg('name_prefix')::text) || chr(1114111))
LIMIT  sqlc.arg('row_limit')::int;

-- name: FindLeadHoldingPhone :one
-- The company's lead that already holds a phone, the oldest first, other than `except` (the lead being
-- edited; NULL when creating). Served by idx_crm_leads_tenant_phone.
SELECT id, assignee_membership_id
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  phone_e164 = $2
  AND  (sqlc.narg('except')::uuid IS NULL OR id <> sqlc.narg('except')::uuid)
ORDER  BY created_at, id
LIMIT  1;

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
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code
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
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code
FROM   crm.crm_leads
WHERE  tenant_id = $1
  AND  source_purchase_id IS NULL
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
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code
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
  AND  (NOT sqlc.arg('manual_only')::bool OR source_purchase_id IS NULL)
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
       profile_updated_at, profile_updated_by_membership_id, contact_name_key, state_code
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
  AND  (NOT sqlc.arg('manual_only')::bool OR source_purchase_id IS NULL)
  AND  (sqlc.narg('cursor_created_at')::timestamptz IS NULL OR
        (created_at, id) < (sqlc.narg('cursor_created_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;
