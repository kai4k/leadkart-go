-- Campaigns (PBI-74): crm.campaigns (closed, never deleted) and crm.campaign_leads (append-only).

-- name: InsertCampaign :exec
INSERT INTO crm.campaigns (id, tenant_id, name, created_by_membership_id, created_at)
VALUES (sqlc.arg(id)::uuid, sqlc.arg(tenant_id)::uuid, sqlc.arg(name)::text, sqlc.arg(created_by_membership_id)::uuid, sqlc.arg(created_at)::timestamptz);

-- name: GetCampaign :one
SELECT id, tenant_id, name, created_by_membership_id, created_at, closed_at
FROM   crm.campaigns
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid AND id = sqlc.arg(id)::uuid;

-- name: LockCampaign :one
SELECT id, tenant_id, name, created_by_membership_id, created_at, closed_at
FROM   crm.campaigns
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid AND id = sqlc.arg(id)::uuid
FOR UPDATE;

-- name: UpdateCampaign :exec
UPDATE crm.campaigns
SET    closed_at = sqlc.narg(closed_at)::timestamptz
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid AND id = sqlc.arg(id)::uuid;

-- name: ListCampaignsPage :many
SELECT id, tenant_id, name, created_by_membership_id, created_at, closed_at
FROM   crm.campaigns
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
  AND  (sqlc.narg(cursor_created_at)::timestamptz IS NULL OR
        (created_at, id) < (sqlc.narg(cursor_created_at)::timestamptz, sqlc.narg(cursor_id)::uuid))
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg(page_size)::int;

-- name: InsertCampaignLeads :execrows
-- Only the company's own leads that were not merged away; a lead already in the campaign stays as it was.
INSERT INTO crm.campaign_leads (tenant_id, campaign_id, lead_id, added_by_membership_id, added_at)
SELECT l.tenant_id, sqlc.arg(campaign_id)::uuid, l.id, sqlc.arg(added_by_membership_id)::uuid, sqlc.arg(added_at)::timestamptz
FROM   crm.crm_leads l
WHERE  l.tenant_id = sqlc.arg(tenant_id)::uuid AND l.id = ANY(sqlc.arg(lead_ids)::uuid[]) AND l.merged_into_id IS NULL
ON CONFLICT (tenant_id, campaign_id, lead_id) DO NOTHING;

-- name: ListCampaignLeadsPage :many
-- A lead merged away since it was added is shown as the lead that took it over.
SELECT m.lead_id AS member_lead_id, m.added_at, l.id, l.contact_name, l.phone_e164, l.city, l.stage,
       EXISTS (SELECT 1 FROM crm.call_logs c
               WHERE  c.tenant_id = m.tenant_id AND c.lead_id IN (m.lead_id, l.id) AND c.logged_at >= m.added_at) AS called
FROM   crm.campaign_leads m
JOIN   crm.crm_leads a ON a.tenant_id = m.tenant_id AND a.id = m.lead_id
JOIN   crm.crm_leads l ON l.tenant_id = a.tenant_id AND l.id = COALESCE(a.merged_into_id, a.id)
WHERE  m.tenant_id = sqlc.arg(tenant_id)::uuid AND m.campaign_id = sqlc.arg(campaign_id)::uuid
  AND  (sqlc.narg(cursor_added_at)::timestamptz IS NULL OR
        (m.added_at, m.lead_id) < (sqlc.narg(cursor_added_at)::timestamptz, sqlc.narg(cursor_lead_id)::uuid))
ORDER  BY m.added_at DESC, m.lead_id DESC
LIMIT  sqlc.arg(page_size)::int;

-- name: CountCampaignResults :one
-- What became of the campaign's leads since each was added.
SELECT count(*) AS targets,
       count(*) FILTER (WHERE EXISTS (SELECT 1 FROM crm.call_logs c
               WHERE c.tenant_id = m.tenant_id AND c.lead_id IN (m.lead_id, l.id) AND c.logged_at >= m.added_at)) AS called,
       count(*) FILTER (WHERE l.converted_at >= m.added_at) AS converted,
       count(*) FILTER (WHERE l.lost_at >= m.added_at) AS lost
FROM   crm.campaign_leads m
JOIN   crm.crm_leads a ON a.tenant_id = m.tenant_id AND a.id = m.lead_id
JOIN   crm.crm_leads l ON l.tenant_id = a.tenant_id AND l.id = COALESCE(a.merged_into_id, a.id)
WHERE  m.tenant_id = sqlc.arg(tenant_id)::uuid AND m.campaign_id = sqlc.arg(campaign_id)::uuid;
