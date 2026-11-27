-- CRM module — the read behind the Home summary (web contract A-1). Read-only, tenant
-- scoped by RLS and by the tenant_id predicate.

-- name: HomeLeadNames :many
-- The name and city of the given leads: a primary-key lookup per id (one call per Home
-- with the few ids its rows need, never one per row). Driven by the ids, one probe each (the
-- LIMIT keeps the planner from flattening the probe into a join that reads the company's
-- leads): as `tenant_id = $1 AND id = ANY($2)` the generic plan walked the company's whole
-- range of idx_crm_leads_tenant_stage_created with the ids as an index filter (review RG1-I4,
-- found by planning it on a realistic company).
SELECT l.id, l.contact_name, l.city
FROM   unnest(sqlc.arg('lead_ids')::uuid[]) AS x(id)
CROSS  JOIN LATERAL (
    SELECT id, contact_name, city FROM crm.crm_leads
    WHERE  tenant_id = sqlc.arg('tenant_id') AND id = x.id
    LIMIT  1
) l;
