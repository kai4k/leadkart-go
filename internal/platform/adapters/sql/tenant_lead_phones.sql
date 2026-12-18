-- Platform module — "already in your CRM": the keyed stand-in of the number each CRM lead of a company holds (marketplace 2.9).

-- name: UpsertTenantLeadPhones :exec
-- One row per (company, CRM lead), replaced when a later event brings the lead's number; an older event never replaces a newer one.
-- A NULL key is a lead with no number.
INSERT INTO platform.tenant_lead_phones (tenant_id, lead_id, phone_key, occurred_at)
SELECT sqlc.arg(tenant_id)::uuid, t.lead_id, (sqlc.arg(phone_keys)::bytea[])[t.ord], sqlc.arg(occurred_at)::timestamptz
FROM   unnest(sqlc.arg(lead_ids)::uuid[]) WITH ORDINALITY AS t(lead_id, ord)
ON CONFLICT (tenant_id, lead_id) DO UPDATE
   SET phone_key = EXCLUDED.phone_key, occurred_at = EXCLUDED.occurred_at
   WHERE platform.tenant_lead_phones.occurred_at <= EXCLUDED.occurred_at;

-- name: TenantHoldsLeadPhone :one
-- Whether a lead of the company's CRM holds the number of this marketplace lead.
SELECT EXISTS (
    SELECT 1
    FROM   platform.tenant_lead_phones tp
    JOIN   platform.platform_leads pl ON pl.phone_key = tp.phone_key
    WHERE  tp.tenant_id = sqlc.arg(tenant_id)::uuid AND pl.id = sqlc.arg(lead_id)::uuid
)::boolean AS held;
