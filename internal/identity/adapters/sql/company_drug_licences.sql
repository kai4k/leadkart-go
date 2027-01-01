-- name: LockCompanyDrugLicences :exec
-- Serialises the adds of one company, so the limit holds under concurrent requests.
SELECT pg_advisory_xact_lock(hashtextextended('identity.company_drug_licences:' || sqlc.arg(tenant_id)::uuid::text, 0));

-- name: CountCompanyDrugLicences :one
SELECT count(*) FROM identity.company_drug_licences WHERE tenant_id = $1;

-- name: InsertCompanyDrugLicence :exec
INSERT INTO identity.company_drug_licences (
    tenant_id, id, forms, number, issuing_state_code, valid_from, valid_to, active, version,
    created_at, updated_at, created_by_membership_id, created_by_operator_person_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13);

-- name: GetCompanyDrugLicence :one
SELECT tenant_id, id, forms, number, issuing_state_code, valid_from, valid_to, active, version,
    created_at, updated_at, created_by_membership_id, created_by_operator_person_id
FROM identity.company_drug_licences WHERE tenant_id = $1 AND id = $2;

-- name: GetCompanyDrugLicenceForUpdate :one
SELECT tenant_id, id, forms, number, issuing_state_code, valid_from, valid_to, active, version,
    created_at, updated_at, created_by_membership_id, created_by_operator_person_id
FROM identity.company_drug_licences WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListCompanyDrugLicences :many
SELECT tenant_id, id, forms, number, issuing_state_code, valid_from, valid_to, active, version,
    created_at, updated_at, created_by_membership_id, created_by_operator_person_id
FROM identity.company_drug_licences
WHERE tenant_id = $1
ORDER BY created_at, id
LIMIT sqlc.arg(page_limit);

-- name: UpdateCompanyDrugLicence :execrows
UPDATE identity.company_drug_licences
SET forms = $3, number = $4, issuing_state_code = $5, valid_from = $6, valid_to = $7,
    active = $8, version = $9, updated_at = $10
WHERE tenant_id = $1 AND id = $2;

-- name: ListCompaniesLicensedOn :many
-- Of the companies asked about, those holding an active licence in force on the day.
SELECT DISTINCT tenant_id FROM identity.company_drug_licences
WHERE tenant_id = ANY(sqlc.arg(tenant_ids)::uuid[])
  AND active
  AND valid_from <= sqlc.arg(day)::date
  AND (valid_to IS NULL OR valid_to >= sqlc.arg(day)::date);

-- name: ListExpiringDrugLicences :many
-- Every company's active licences whose last valid day is in the window, for the daily notice.
SELECT tenant_id, id, number, valid_to FROM identity.company_drug_licences
WHERE active
  AND valid_to BETWEEN sqlc.arg(from_day)::date AND sqlc.arg(to_day)::date
ORDER BY tenant_id, valid_to, id;
