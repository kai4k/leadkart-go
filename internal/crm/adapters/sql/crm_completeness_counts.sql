-- name: CompletenessCustomerCounts :one
-- GET /data-completeness (workbook importer Task 12): the company's customers (kind customer: a lead at
-- stage converted, preflight M13; a lead's own missing_fields name its gaps at any stage, review t4, but
-- the counts, like ?missing=, read the customers), how many miss a field, and how many miss each one.
-- Every predicate is ListCustomerCrmLeadsPage's ?missing= filter and mirrors CrmLead.MissingFields
-- (TestCompletenessCounts_Crm_MatchTheDomain holds them equal).
SELECT count(*)::bigint AS records,
       count(*) FILTER (WHERE phone_e164 IS NULL OR pincode = '' OR address_line1 IS NULL OR state_code IS NULL OR assignee_membership_id IS NULL)::bigint AS incomplete,
       count(*) FILTER (WHERE phone_e164 IS NULL)::bigint AS phone,
       count(*) FILTER (WHERE pincode = '')::bigint AS pincode,
       count(*) FILTER (WHERE address_line1 IS NULL)::bigint AS address,
       count(*) FILTER (WHERE state_code IS NULL)::bigint AS state_code,
       count(*) FILTER (WHERE assignee_membership_id IS NULL)::bigint AS owner
FROM   crm.crm_leads
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    stage = 'converted';
