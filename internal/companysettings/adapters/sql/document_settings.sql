-- companysettings module — what a company prints on its documents. Tenant scoping is enforced by
-- RLS (the adapter binds app.tenant_id via the transactor); WHERE clauses key on tenant_id anyway.

-- name: GetDocumentSettings :one
SELECT tenant_id, logo_file_id, phone, email, website, signatory_name, signatory_title,
       signature_file_id, print_bank_account_id, upi_id, show_upi_qr, invoice_terms, declaration,
       jurisdiction, copy_labels, version, updated_at, created_by_membership_id, updated_by_membership_id,
       updated_by_operator_person_id
FROM   companysettings.document_settings
WHERE  tenant_id = $1;

-- name: GetDocumentSettingsForUpdate :one
-- Row-locks the company's settings so concurrent saves serialise; the version check then runs on
-- the locked row.
SELECT tenant_id, logo_file_id, phone, email, website, signatory_name, signatory_title,
       signature_file_id, print_bank_account_id, upi_id, show_upi_qr, invoice_terms, declaration,
       jurisdiction, copy_labels, version, updated_at, created_by_membership_id, updated_by_membership_id,
       updated_by_operator_person_id
FROM   companysettings.document_settings
WHERE  tenant_id = $1
FOR UPDATE;

-- name: InsertDocumentSettingsIfAbsent :exec
-- Creates the row at version 0 so it can be locked. A concurrent creator wins harmlessly.
INSERT INTO companysettings.document_settings (tenant_id, version, updated_at)
VALUES ($1, 0, now())
ON CONFLICT (tenant_id) DO NOTHING;

-- name: UpdateDocumentSettings :exec
UPDATE companysettings.document_settings SET
    logo_file_id                  = $2,
    phone                         = $3,
    email                         = $4,
    website                       = $5,
    signatory_name                = $6,
    signatory_title               = $7,
    signature_file_id             = $8,
    print_bank_account_id         = $9,
    upi_id                        = $10,
    show_upi_qr                   = $11,
    invoice_terms                 = $12,
    declaration                   = $13,
    jurisdiction                  = $14,
    copy_labels                   = $15,
    version                       = $16,
    updated_at                    = $17,
    updated_by_membership_id      = $18,
    updated_by_operator_person_id = $19,
    created_by_membership_id      = coalesce(created_by_membership_id, $18)
WHERE tenant_id = $1;
