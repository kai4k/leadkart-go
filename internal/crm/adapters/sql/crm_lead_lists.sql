-- The lead list statements (plan W3 lists 3, Tasks 2 to 4). GENERATED ONCE from one filter block and
-- one keyset per sort: edit a filter in every statement (the gates in lead_sorts_explain_integration_test.go
-- read each from here). Every statement binds its keyset bound, the first page included
-- (pagination.FirstPage*); a nullable sort walks two segments, each its own statement and index, the
-- cursor's z flag saying which. The reader runs custom plans (JoinTxPgxTenantCustomPlans), so the
-- optional filters fold away per call.
--
-- Company statements (ListCrmLeads*) read the company's index range; the scoped ones
-- (ListCrmLeadsOfMembers*) read one page per member of an assignee list, LATERAL, and merge: bounded by
-- the members, never the company.

-- name: ListCustomerCrmLeadsPage :many
-- The customers (kind customer: a lead at stage converted) of ?missing= and of ?source=imported, through the
-- customers' own partial index idx_crm_leads_tenant_customers_created: `stage = 'converted'` is a literal here,
-- so the index serves it under a generic plan too. Same filters, keyset and order as ListCrmLeadsPage.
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
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  stage = 'converted'
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  (NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.arg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
  AND  CASE sqlc.arg('missing')::text
           WHEN ''           THEN true
           WHEN 'phone'      THEN stage = 'converted' AND phone_e164 IS NULL
           WHEN 'pincode'    THEN stage = 'converted' AND pincode = ''
           WHEN 'address'    THEN stage = 'converted' AND address_line1 IS NULL
           WHEN 'state_code' THEN stage = 'converted' AND state_code IS NULL
           WHEN 'owner'      THEN stage = 'converted' AND assignee_membership_id IS NULL
           ELSE false
       END
  AND  (created_at, id) < (sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListManualCrmLeadsPage :many
-- ?source=manual: the leads typed in by hand, a small slice of a company that buys its leads. `source_purchase_id IS
-- NULL` is a literal so the partial index idx_crm_leads_tenant_manual_created serves it under a generic plan too.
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
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  source_purchase_id IS NULL
  AND  import_id IS NULL
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  (NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.arg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
  AND  CASE sqlc.arg('missing')::text
           WHEN ''           THEN true
           WHEN 'phone'      THEN stage = 'converted' AND phone_e164 IS NULL
           WHEN 'pincode'    THEN stage = 'converted' AND pincode = ''
           WHEN 'address'    THEN stage = 'converted' AND address_line1 IS NULL
           WHEN 'state_code' THEN stage = 'converted' AND state_code IS NULL
           WHEN 'owner'      THEN stage = 'converted' AND assignee_membership_id IS NULL
           ELSE false
       END
  AND  (created_at, id) < (sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListUnassignedCrmLeadsPage :many
-- The pool (owner=none): leads with no assignee, through idx_crm_leads_tenant_unassigned_created. The caller's
-- scope is checked before (a scope that cannot see the pool never reaches this statement).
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
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  assignee_membership_id IS NULL
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  (NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  CASE sqlc.arg('missing')::text
           WHEN ''           THEN true
           WHEN 'phone'      THEN stage = 'converted' AND phone_e164 IS NULL
           WHEN 'pincode'    THEN stage = 'converted' AND pincode = ''
           WHEN 'address'    THEN stage = 'converted' AND address_line1 IS NULL
           WHEN 'state_code' THEN stage = 'converted' AND state_code IS NULL
           WHEN 'owner'      THEN stage = 'converted' AND assignee_membership_id IS NULL
           ELSE false
       END
  AND  (created_at, id) < (sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListBatchCrmLeadsPage :many
-- "The book X left" (ADR 0077): the leads one handover (or one bulk call) moved, newest first. The batch is a
-- mandatory predicate, so the plan starts from the batch's rows in idx_assignment_history_tenant_batch, reads
-- those leads by primary key and sorts the batch, bounded by it and never by the company.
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
WHERE  l.tenant_id = sqlc.arg('tenant_id')::uuid
  AND  l.id IN (SELECT h.lead_id FROM crm.assignment_history h
              WHERE h.tenant_id = sqlc.arg('tenant_id')::uuid AND h.batch_id = sqlc.arg('batch_id')::uuid)
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  (NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.arg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
  AND  CASE sqlc.arg('missing')::text
           WHEN ''           THEN true
           WHEN 'phone'      THEN stage = 'converted' AND phone_e164 IS NULL
           WHEN 'pincode'    THEN stage = 'converted' AND pincode = ''
           WHEN 'address'    THEN stage = 'converted' AND address_line1 IS NULL
           WHEN 'state_code' THEN stage = 'converted' AND state_code IS NULL
           WHEN 'owner'      THEN stage = 'converted' AND assignee_membership_id IS NULL
           ELSE false
       END
  AND  (created_at, id) < (sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsByCreatedAsc :many
-- created:asc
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
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  (created_at, id) > (sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  (NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.arg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
ORDER  BY created_at ASC, id ASC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsOfMembersByCreatedAsc :many
-- Created Asc for an assignee list (the caller's own book, or its team's): one page per member through the
-- member's own index range, merged. Never the company; the sort sees at most members x page_size rows.
SELECT l.*
FROM   unnest(sqlc.arg('members')::uuid[]) AS m(member_id)
CROSS  JOIN LATERAL (SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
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
                     WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
                       AND  assignee_membership_id = m.member_id
          AND  (created_at, id) > (sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
          AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
          AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
          AND  (NOT sqlc.arg('source_set')::bool
                OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
                OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
                OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
          AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
          AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
          AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
          AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
          AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
          AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
          AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
          AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
          AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
          AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
          AND  (sqlc.narg('phone_prefix')::text IS NULL
                OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
          AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
          AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
          AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
          AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
          AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
          AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
          AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
          AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
                OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
          AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
          AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
          AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
          AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
          AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
          AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
                     ORDER  BY created_at ASC, id ASC
                     LIMIT  sqlc.arg('page_size')::int) l
ORDER  BY l.created_at ASC, l.id ASC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsByCreatedDesc :many
-- created:desc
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
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  (created_at, id) < (sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  (NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.arg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsOfMembersByCreatedDesc :many
-- Created Desc for an assignee list (the caller's own book, or its team's): one page per member through the
-- member's own index range, merged. Never the company; the sort sees at most members x page_size rows.
SELECT l.*
FROM   unnest(sqlc.arg('members')::uuid[]) AS m(member_id)
CROSS  JOIN LATERAL (SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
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
                     WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
                       AND  assignee_membership_id = m.member_id
          AND  (created_at, id) < (sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
          AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
          AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
          AND  (NOT sqlc.arg('source_set')::bool
                OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
                OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
                OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
          AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
          AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
          AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
          AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
          AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
          AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
          AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
          AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
          AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
          AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
          AND  (sqlc.narg('phone_prefix')::text IS NULL
                OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
          AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
          AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
          AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
          AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
          AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
          AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
          AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
          AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
                OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
          AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
          AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
          AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
          AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
          AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
          AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
                     ORDER  BY created_at DESC, id DESC
                     LIMIT  sqlc.arg('page_size')::int) l
ORDER  BY l.created_at DESC, l.id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsByLastContactedDesc :many
-- last_contacted:desc, contacted leads first (the never-contacted follow in their own segment)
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
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  last_contacted_at IS NOT NULL
  AND  (last_contacted_at, id) < (sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  (NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.arg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
ORDER  BY last_contacted_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsOfMembersByLastContactedDesc :many
-- LastContacted Desc for an assignee list (the caller's own book, or its team's): one page per member through the
-- member's own index range, merged. Never the company; the sort sees at most members x page_size rows.
SELECT l.*
FROM   unnest(sqlc.arg('members')::uuid[]) AS m(member_id)
CROSS  JOIN LATERAL (SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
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
                     WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
                       AND  assignee_membership_id = m.member_id
          AND  last_contacted_at IS NOT NULL
          AND  (last_contacted_at, id) < (sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
          AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
          AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
          AND  (NOT sqlc.arg('source_set')::bool
                OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
                OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
                OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
          AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
          AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
          AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
          AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
          AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
          AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
          AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
          AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
          AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
          AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
          AND  (sqlc.narg('phone_prefix')::text IS NULL
                OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
          AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
          AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
          AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
          AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
          AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
          AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
          AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
          AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
                OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
          AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
          AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
          AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
          AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
          AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
          AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
                     ORDER  BY last_contacted_at DESC, id DESC
                     LIMIT  sqlc.arg('page_size')::int) l
ORDER  BY l.last_contacted_at DESC, l.id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsByLastContactedAsc :many
-- last_contacted:asc, after the never-contacted segment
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
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  last_contacted_at IS NOT NULL
  AND  (last_contacted_at, id) > (sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  (NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.arg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
ORDER  BY last_contacted_at ASC, id ASC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsOfMembersByLastContactedAsc :many
-- LastContacted Asc for an assignee list (the caller's own book, or its team's): one page per member through the
-- member's own index range, merged. Never the company; the sort sees at most members x page_size rows.
SELECT l.*
FROM   unnest(sqlc.arg('members')::uuid[]) AS m(member_id)
CROSS  JOIN LATERAL (SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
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
                     WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
                       AND  assignee_membership_id = m.member_id
          AND  last_contacted_at IS NOT NULL
          AND  (last_contacted_at, id) > (sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
          AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
          AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
          AND  (NOT sqlc.arg('source_set')::bool
                OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
                OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
                OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
          AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
          AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
          AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
          AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
          AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
          AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
          AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
          AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
          AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
          AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
          AND  (sqlc.narg('phone_prefix')::text IS NULL
                OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
          AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
          AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
          AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
          AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
          AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
          AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
          AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
          AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
                OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
          AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
          AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
          AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
          AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
          AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
          AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
                     ORDER  BY last_contacted_at ASC, id ASC
                     LIMIT  sqlc.arg('page_size')::int) l
ORDER  BY l.last_contacted_at ASC, l.id ASC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsByNextFollowUpAsc :many
-- next_follow_up:asc, leads with a pending reminder first (the rest follow in their own segment)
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
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  next_follow_up_at IS NOT NULL
  AND  (next_follow_up_at, id) > (sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  (NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.arg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
ORDER  BY next_follow_up_at ASC, id ASC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsOfMembersByNextFollowUpAsc :many
-- NextFollowUp Asc for an assignee list (the caller's own book, or its team's): one page per member through the
-- member's own index range, merged. Never the company; the sort sees at most members x page_size rows.
SELECT l.*
FROM   unnest(sqlc.arg('members')::uuid[]) AS m(member_id)
CROSS  JOIN LATERAL (SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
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
                     WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
                       AND  assignee_membership_id = m.member_id
          AND  next_follow_up_at IS NOT NULL
          AND  (next_follow_up_at, id) > (sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
          AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
          AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
          AND  (NOT sqlc.arg('source_set')::bool
                OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
                OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
                OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
          AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
          AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
          AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
          AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
          AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
          AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
          AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
          AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
          AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
          AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
          AND  (sqlc.narg('phone_prefix')::text IS NULL
                OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
          AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
          AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
          AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
          AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
          AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
          AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
          AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
          AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
                OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
          AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
          AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
          AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
          AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
          AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
          AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
                     ORDER  BY next_follow_up_at ASC, id ASC
                     LIMIT  sqlc.arg('page_size')::int) l
ORDER  BY l.next_follow_up_at ASC, l.id ASC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsByNameAsc :many
-- name:asc, by the stored name key lower(btrim(contact_name))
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
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  (contact_name_key, id) > (sqlc.arg('cursor_text')::text, sqlc.arg('cursor_id')::uuid)
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  (NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.arg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
ORDER  BY contact_name_key ASC, id ASC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsOfMembersByNameAsc :many
-- Name Asc for an assignee list (the caller's own book, or its team's): one page per member through the
-- member's own index range, merged. Never the company; the sort sees at most members x page_size rows.
SELECT l.*
FROM   unnest(sqlc.arg('members')::uuid[]) AS m(member_id)
CROSS  JOIN LATERAL (SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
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
                     WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
                       AND  assignee_membership_id = m.member_id
          AND  (contact_name_key, id) > (sqlc.arg('cursor_text')::text, sqlc.arg('cursor_id')::uuid)
          AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
          AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
          AND  (NOT sqlc.arg('source_set')::bool
                OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
                OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
                OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
          AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
          AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
          AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
          AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
          AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
          AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
          AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
          AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
          AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
          AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
          AND  (sqlc.narg('phone_prefix')::text IS NULL
                OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
          AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
          AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
          AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
          AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
          AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
          AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
          AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
          AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
                OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
          AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
          AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
          AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
          AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
          AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
          AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
                     ORDER  BY contact_name_key ASC, id ASC
                     LIMIT  sqlc.arg('page_size')::int) l
ORDER  BY l.contact_name_key ASC, l.id ASC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsByNameDesc :many
-- name:desc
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
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  (contact_name_key, id) < (sqlc.arg('cursor_text')::text, sqlc.arg('cursor_id')::uuid)
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  (NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.arg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
ORDER  BY contact_name_key DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsOfMembersByNameDesc :many
-- Name Desc for an assignee list (the caller's own book, or its team's): one page per member through the
-- member's own index range, merged. Never the company; the sort sees at most members x page_size rows.
SELECT l.*
FROM   unnest(sqlc.arg('members')::uuid[]) AS m(member_id)
CROSS  JOIN LATERAL (SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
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
                     WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
                       AND  assignee_membership_id = m.member_id
          AND  (contact_name_key, id) < (sqlc.arg('cursor_text')::text, sqlc.arg('cursor_id')::uuid)
          AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
          AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
          AND  (NOT sqlc.arg('source_set')::bool
                OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
                OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
                OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
          AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
          AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
          AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
          AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
          AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
          AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
          AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
          AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
          AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
          AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
          AND  (sqlc.narg('phone_prefix')::text IS NULL
                OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
          AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
          AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
          AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
          AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
          AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
          AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
          AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
          AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
                OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
          AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
          AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
          AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
          AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
          AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
          AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
                     ORDER  BY contact_name_key DESC, id DESC
                     LIMIT  sqlc.arg('page_size')::int) l
ORDER  BY l.contact_name_key DESC, l.id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsByTemperatureDesc :many
-- temperature:desc (hot first), newest first within a rank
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
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  (temperature_rank, created_at, id) < (sqlc.arg('cursor_num')::bigint, sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  (NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.arg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
ORDER  BY temperature_rank DESC, created_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsOfMembersByTemperatureDesc :many
-- Temperature Desc for an assignee list (the caller's own book, or its team's): one page per member through the
-- member's own index range, merged. Never the company; the sort sees at most members x page_size rows.
SELECT l.*
FROM   unnest(sqlc.arg('members')::uuid[]) AS m(member_id)
CROSS  JOIN LATERAL (SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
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
                     WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
                       AND  assignee_membership_id = m.member_id
          AND  (temperature_rank, created_at, id) < (sqlc.arg('cursor_num')::bigint, sqlc.arg('cursor_time')::timestamptz, sqlc.arg('cursor_id')::uuid)
          AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
          AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
          AND  (NOT sqlc.arg('source_set')::bool
                OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
                OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
                OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
          AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
          AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
          AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
          AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
          AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
          AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
          AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
          AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
          AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
          AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
          AND  (sqlc.narg('phone_prefix')::text IS NULL
                OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
          AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
          AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
          AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
          AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
          AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
          AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
          AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
          AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
                OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
          AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
          AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
          AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
          AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
          AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
          AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
                     ORDER  BY temperature_rank DESC, created_at DESC, id DESC
                     LIMIT  sqlc.arg('page_size')::int) l
ORDER  BY l.temperature_rank DESC, l.created_at DESC, l.id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsByLastContactedNullsDesc :many
-- The null segment of LastContacted: the leads with no last_contacted_at, by id DESC, after (or before) the non-null segment;
-- the cursor's z flag says the walk is here, and only its id is compared.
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
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  last_contacted_at IS NULL
  AND  id < sqlc.arg('cursor_id')::uuid
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  (NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.arg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
ORDER  BY id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsOfMembersByLastContactedNullsDesc :many
-- The null segment of LastContacted for an assignee list: one page per member, merged by id DESC.
SELECT l.*
FROM   unnest(sqlc.arg('members')::uuid[]) AS m(member_id)
CROSS  JOIN LATERAL (SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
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
                     WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
                       AND  assignee_membership_id = m.member_id
                       AND  last_contacted_at IS NULL
                       AND  id < sqlc.arg('cursor_id')::uuid
          AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
          AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
          AND  (NOT sqlc.arg('source_set')::bool
                OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
                OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
                OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
          AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
          AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
          AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
          AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
          AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
          AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
          AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
          AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
          AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
          AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
          AND  (sqlc.narg('phone_prefix')::text IS NULL
                OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
          AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
          AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
          AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
          AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
          AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
          AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
          AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
          AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
                OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
          AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
          AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
          AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
          AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
          AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
          AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
                     ORDER  BY id DESC
                     LIMIT  sqlc.arg('page_size')::int) l
ORDER  BY l.id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsByLastContactedNullsAsc :many
-- The null segment of LastContacted: the leads with no last_contacted_at, by id ASC, after (or before) the non-null segment;
-- the cursor's z flag says the walk is here, and only its id is compared.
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
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  last_contacted_at IS NULL
  AND  id > sqlc.arg('cursor_id')::uuid
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  (NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.arg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
ORDER  BY id ASC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsOfMembersByLastContactedNullsAsc :many
-- The null segment of LastContacted for an assignee list: one page per member, merged by id ASC.
SELECT l.*
FROM   unnest(sqlc.arg('members')::uuid[]) AS m(member_id)
CROSS  JOIN LATERAL (SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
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
                     WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
                       AND  assignee_membership_id = m.member_id
                       AND  last_contacted_at IS NULL
                       AND  id > sqlc.arg('cursor_id')::uuid
          AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
          AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
          AND  (NOT sqlc.arg('source_set')::bool
                OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
                OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
                OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
          AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
          AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
          AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
          AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
          AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
          AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
          AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
          AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
          AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
          AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
          AND  (sqlc.narg('phone_prefix')::text IS NULL
                OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
          AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
          AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
          AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
          AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
          AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
          AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
          AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
          AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
                OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
          AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
          AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
          AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
          AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
          AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
          AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
                     ORDER  BY id ASC
                     LIMIT  sqlc.arg('page_size')::int) l
ORDER  BY l.id ASC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsByNextFollowUpNullsAsc :many
-- The null segment of NextFollowUp: the leads with no next_follow_up_at, by id ASC, after (or before) the non-null segment;
-- the cursor's z flag says the walk is here, and only its id is compared.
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
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  next_follow_up_at IS NULL
  AND  id > sqlc.arg('cursor_id')::uuid
  AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
  AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
  AND  (NOT sqlc.arg('source_set')::bool
        OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
        OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
        OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
  AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
  AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
  AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
  AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
  AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
  AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
  AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
  AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
  AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
  AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
  AND  (sqlc.narg('phone_prefix')::text IS NULL
        OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
  AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
  AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
  AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
  AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
  AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
  AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
        OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
  AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
  AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
  AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
  AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
  AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
  AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
  AND  (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.arg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
ORDER  BY id ASC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCrmLeadsOfMembersByNextFollowUpNullsAsc :many
-- The null segment of NextFollowUp for an assignee list: one page per member, merged by id ASC.
SELECT l.*
FROM   unnest(sqlc.arg('members')::uuid[]) AS m(member_id)
CROSS  JOIN LATERAL (SELECT id, tenant_id, source_purchase_id, source_platform_lead_id,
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
                     WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
                       AND  assignee_membership_id = m.member_id
                       AND  next_follow_up_at IS NULL
                       AND  id > sqlc.arg('cursor_id')::uuid
          AND  (sqlc.narg('stages')::text[] IS NULL OR stage = ANY(sqlc.narg('stages')::text[]))
          AND  (sqlc.narg('temperatures')::text[] IS NULL OR temperature = ANY(sqlc.narg('temperatures')::text[]))
          AND  (NOT sqlc.arg('source_set')::bool
                OR (sqlc.arg('want_purchased')::bool AND source_purchase_id IS NOT NULL)
                OR (sqlc.arg('want_manual')::bool AND source_purchase_id IS NULL AND import_id IS NULL)
                OR (sqlc.arg('want_imported')::bool AND import_id IS NOT NULL))
          AND  (sqlc.narg('cities')::text[] IS NULL OR city_key = ANY(sqlc.narg('cities')::text[]))
          AND  (sqlc.narg('districts')::text[] IS NULL OR district = ANY(sqlc.narg('districts')::text[]))
          AND  (sqlc.narg('states')::text[] IS NULL OR state_code = ANY(sqlc.narg('states')::text[]))
          AND  (sqlc.narg('pincodes')::text[] IS NULL OR pincode = ANY(sqlc.narg('pincodes')::text[]))
          AND  (sqlc.narg('business_types')::text[] IS NULL OR business_type = ANY(sqlc.narg('business_types')::text[]))
          AND  (sqlc.narg('medicine_systems')::text[] IS NULL OR medicine_system = ANY(sqlc.narg('medicine_systems')::text[]))
          AND  (sqlc.narg('product_ranges')::text[] IS NULL OR product_ranges @> sqlc.narg('product_ranges')::text[])
          AND  (sqlc.narg('dosage_forms')::text[] IS NULL OR dosage_forms @> sqlc.narg('dosage_forms')::text[])
          AND  (sqlc.narg('name_query')::text IS NULL OR contact_name ILIKE sqlc.narg('name_query')::text)
          AND  (sqlc.narg('phone_exact')::text IS NULL OR phone_key = sqlc.narg('phone_exact')::text)
          AND  (sqlc.narg('phone_prefix')::text IS NULL
                OR (phone_key >= sqlc.narg('phone_prefix')::text AND phone_key < sqlc.narg('phone_prefix')::text || chr(1114111)))
          AND  (sqlc.narg('gstin')::text IS NULL OR gstin_key = sqlc.narg('gstin')::text)
          AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
          AND  (sqlc.narg('created_to')::timestamptz IS NULL OR created_at < sqlc.narg('created_to')::timestamptz)
          AND  (sqlc.narg('converted_from')::timestamptz IS NULL OR converted_at >= sqlc.narg('converted_from')::timestamptz)
          AND  (sqlc.narg('converted_to')::timestamptz IS NULL OR converted_at < sqlc.narg('converted_to')::timestamptz)
          AND  (sqlc.narg('last_contacted_from')::timestamptz IS NULL OR last_contacted_at >= sqlc.narg('last_contacted_from')::timestamptz)
          AND  (sqlc.narg('last_contacted_to')::timestamptz IS NULL OR last_contacted_at < sqlc.narg('last_contacted_to')::timestamptz)
          AND  (sqlc.narg('not_contacted_since')::timestamptz IS NULL
                OR last_contacted_at IS NULL OR last_contacted_at < sqlc.narg('not_contacted_since')::timestamptz)
          AND  (sqlc.narg('follow_up_from')::timestamptz IS NULL OR next_follow_up_at >= sqlc.narg('follow_up_from')::timestamptz)
          AND  (sqlc.narg('follow_up_to')::timestamptz IS NULL OR next_follow_up_at < sqlc.narg('follow_up_to')::timestamptz)
          AND  (NOT sqlc.arg('no_follow_up')::bool OR next_follow_up_at IS NULL)
          AND  (NOT sqlc.arg('has_phone')::bool OR phone_e164 IS NOT NULL)
          AND  (NOT sqlc.arg('has_gst_flag')::bool OR has_gst)
          AND  (NOT sqlc.arg('has_drug_licence_flag')::bool OR has_drug_licence)
                     ORDER  BY id ASC
                     LIMIT  sqlc.arg('page_size')::int) l
ORDER  BY l.id ASC
LIMIT  sqlc.arg('page_size')::int;

