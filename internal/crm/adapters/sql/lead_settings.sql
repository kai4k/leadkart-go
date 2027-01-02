-- A company's lead settings (PBI-74): crm.lead_settings, one row per company, never deleted.

-- name: GetLeadSettings :one
SELECT tenant_id, mature_after_days, web_form_key, web_form_title, custom_fields, version, updated_at, updated_by_membership_id
FROM   crm.lead_settings
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid;

-- name: LockLeadSettings :one
SELECT tenant_id, mature_after_days, web_form_key, web_form_title, custom_fields, version, updated_at, updated_by_membership_id
FROM   crm.lead_settings
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
FOR UPDATE;

-- name: InsertLeadSettings :execrows
-- A first write that lost the race to a rival writes no row.
INSERT INTO crm.lead_settings (tenant_id, mature_after_days, web_form_key, web_form_title, custom_fields, version, updated_at, updated_by_membership_id)
VALUES (sqlc.arg(tenant_id)::uuid, sqlc.arg(mature_after_days)::int, sqlc.narg(web_form_key)::text, sqlc.arg(web_form_title)::text,
        sqlc.arg(custom_fields)::jsonb, sqlc.arg(version)::bigint, sqlc.arg(updated_at)::timestamptz, sqlc.arg(updated_by_membership_id)::uuid)
ON CONFLICT (tenant_id) DO NOTHING;

-- name: UpdateLeadSettings :exec
UPDATE crm.lead_settings
SET    mature_after_days = sqlc.arg(mature_after_days)::int, web_form_key = sqlc.narg(web_form_key)::text,
       web_form_title = sqlc.arg(web_form_title)::text, custom_fields = sqlc.arg(custom_fields)::jsonb,
       version = sqlc.arg(version)::bigint, updated_at = sqlc.arg(updated_at)::timestamptz,
       updated_by_membership_id = sqlc.arg(updated_by_membership_id)::uuid
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid;

-- name: GetTenantByWebFormKeyAllTenants :one
-- Platform scope: the public form's caller names no company, only the key.
SELECT tenant_id
FROM   crm.lead_settings
WHERE  web_form_key = sqlc.arg(web_form_key)::text;
