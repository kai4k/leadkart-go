-- LeadKart Go — what a company prints on its documents (documents lane): letterhead images and
-- contacts, signatory, the bank account and UPI id money is paid to, terms and copy labels. One row
-- per company, never deleted. The file ids name documents module files; no cross-schema reference.

-- +goose Up
-- +goose StatementBegin
CREATE TABLE companysettings.document_settings (
    tenant_id uuid PRIMARY KEY,
    logo_file_id uuid,
    phone varchar(20) NOT NULL DEFAULT '',
    email varchar(254) NOT NULL DEFAULT '',
    website varchar(200) NOT NULL DEFAULT '',
    signatory_name varchar(100) NOT NULL DEFAULT '',
    signatory_title varchar(60) NOT NULL DEFAULT 'Authorised signatory',
    signature_file_id uuid,
    print_bank_account_id uuid REFERENCES companysettings.bank_accounts (id),
    upi_id varchar(255) NOT NULL DEFAULT '',
    show_upi_qr boolean NOT NULL DEFAULT false,
    invoice_terms varchar(2000) NOT NULL DEFAULT '',
    declaration varchar(1000) NOT NULL DEFAULT '',
    jurisdiction varchar(100) NOT NULL DEFAULT '',
    copy_labels jsonb NOT NULL DEFAULT '{}'::jsonb,
    version bigint NOT NULL,
    updated_at timestamptz NOT NULL,
    created_by_membership_id uuid,
    updated_by_membership_id uuid,
    updated_by_operator_person_id uuid,
    CONSTRAINT companysettings_document_settings_qr_check CHECK (NOT show_upi_qr OR upi_id <> ''),
    CONSTRAINT companysettings_document_settings_version_check CHECK (version >= 0)
);

ALTER TABLE companysettings.document_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE companysettings.document_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY companysettings_document_settings_select ON companysettings.document_settings FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY companysettings_document_settings_insert ON companysettings.document_settings FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY companysettings_document_settings_update ON companysettings.document_settings FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE DELETE ON companysettings.document_settings FROM leadkart_app;
        GRANT SELECT, INSERT, UPDATE ON companysettings.document_settings TO leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while a company has saved settings.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM companysettings.document_settings) THEN
        RAISE EXCEPTION 'migration 20261230010004 down: document settings exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

DROP TABLE IF EXISTS companysettings.document_settings;
-- +goose StatementEnd
