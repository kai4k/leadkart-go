-- name: LockCrmLeadForContacts :exec
-- Serialises the adds of one lead, so that the count under it holds.
SELECT id FROM crm.crm_leads WHERE tenant_id = $1 AND id = $2 FOR NO KEY UPDATE;

-- name: CountLeadContacts :one
SELECT count(*) FROM crm.lead_contacts WHERE tenant_id = $1 AND lead_id = $2;

-- name: InsertLeadContact :exec
INSERT INTO crm.lead_contacts (id, tenant_id, lead_id, name, role, phone_e164, email, active, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10);

-- name: GetLeadContactForUpdate :one
SELECT id, tenant_id, lead_id, name, role, phone_e164, email, active, created_at, updated_at, phone_key
FROM crm.lead_contacts WHERE tenant_id = $1 AND lead_id = $2 AND id = $3 FOR UPDATE;

-- name: UpdateLeadContact :exec
UPDATE crm.lead_contacts SET name = $3, role = $4, phone_e164 = $5, email = $6, active = $7, updated_at = $8
WHERE tenant_id = $1 AND id = $2;

-- name: ListLeadContacts :many
-- Unpaged: a lead holds at most contactperson.MaxPerLead, which is this limit.
SELECT id, tenant_id, lead_id, name, role, phone_e164, email, active, created_at, updated_at, phone_key
FROM crm.lead_contacts WHERE tenant_id = $1 AND lead_id = $2 ORDER BY created_at, id LIMIT 100;

-- name: ListLeadLicences :many
SELECT tenant_id, lead_id, number, forms, valid_from, valid_to, active, created_at, updated_at
FROM crm.lead_licences WHERE tenant_id = $1 AND lead_id = $2 ORDER BY created_at, number;

-- name: UpsertLeadLicence :exec
INSERT INTO crm.lead_licences (tenant_id, lead_id, number, forms, valid_from, valid_to, active, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)
ON CONFLICT (tenant_id, lead_id, number) DO UPDATE
SET forms = EXCLUDED.forms, valid_from = EXCLUDED.valid_from, valid_to = EXCLUDED.valid_to,
    active = EXCLUDED.active, updated_at = EXCLUDED.updated_at;
