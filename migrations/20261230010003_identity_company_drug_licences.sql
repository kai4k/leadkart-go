-- LeadKart Go — a company's drug licences as a list with validity (documents lane).
--
-- A company holds several licences (Forms 20B/21B and more), each with its own number, issuing state
-- and dates, so the single identity.tenants.drug_licence_number column is replaced by a table. No
-- licence is deleted (ADR 0071): a surrendered one is made inactive. Pre-launch: nothing is carried over.

-- +goose Up
-- +goose StatementBegin
CREATE TABLE identity.company_drug_licences (
    tenant_id uuid NOT NULL REFERENCES identity.tenants (id),
    id uuid NOT NULL,
    forms text[] NOT NULL,
    number text NOT NULL,
    issuing_state_code varchar(2) NOT NULL,
    valid_from date NOT NULL,
    valid_to date,
    active boolean NOT NULL,
    version bigint NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    created_by_membership_id uuid,
    created_by_operator_person_id uuid,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT identity_company_drug_licences_forms_check CHECK (cardinality(forms) BETWEEN 1 AND 4
        AND forms <@ ARRAY['20B', '21B', '20C', '21C', '20D', '21D', '20G', '21G', '25', '28']::text[]),
    CONSTRAINT identity_company_drug_licences_number_check CHECK (number <> ''),
    CONSTRAINT identity_company_drug_licences_validity_check CHECK (valid_to IS NULL OR valid_to >= valid_from),
    CONSTRAINT identity_company_drug_licences_version_check CHECK (version >= 1),
    CONSTRAINT identity_company_drug_licences_creator_check
        CHECK (num_nonnulls(created_by_membership_id, created_by_operator_person_id) = 1)
);
CREATE UNIQUE INDEX uq_identity_company_drug_licences_number
    ON identity.company_drug_licences (tenant_id, number);

ALTER TABLE identity.company_drug_licences ENABLE ROW LEVEL SECURITY;
ALTER TABLE identity.company_drug_licences FORCE ROW LEVEL SECURITY;
CREATE POLICY identity_company_drug_licences_select ON identity.company_drug_licences FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY identity_company_drug_licences_insert ON identity.company_drug_licences FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY identity_company_drug_licences_update ON identity.company_drug_licences FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE DELETE ON identity.company_drug_licences FROM leadkart_app;
        GRANT SELECT, INSERT, UPDATE ON identity.company_drug_licences TO leadkart_app;
    END IF;
END
$$;

ALTER TABLE identity.tenants DROP COLUMN drug_licence_number;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while a licence exists.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM identity.company_drug_licences) THEN
        RAISE EXCEPTION 'migration 20261230010003 down: drug licences exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

DROP TABLE IF EXISTS identity.company_drug_licences;
ALTER TABLE identity.tenants ADD COLUMN IF NOT EXISTS drug_licence_number text NOT NULL DEFAULT '';
-- +goose StatementEnd
