-- CRM module — the read behind the Home summary (web contract A-1). Read-only, tenant
-- scoped by RLS and by the tenant_id predicate.

-- name: HomeLeadNames :many
-- The name and city of the given leads: a primary-key lookup per id (one call per Home
-- with the few ids its rows need, never one per row).
SELECT id, contact_name, city
FROM   crm.crm_leads
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id = ANY(sqlc.arg('lead_ids')::uuid[]);
