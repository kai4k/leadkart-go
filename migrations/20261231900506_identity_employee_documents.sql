-- LeadKart Go — a member's employee documents (T24, P-1).
--
-- The row names a file of the documents module (no cross-schema key); a file is attached once. A
-- document is archived, never deleted (ADR 0071).

-- +goose Up
-- +goose StatementBegin
CREATE TABLE identity.employee_documents (
    tenant_id uuid NOT NULL REFERENCES identity.tenants (id),
    id uuid NOT NULL,
    membership_id uuid NOT NULL,
    kind text NOT NULL,
    title text NOT NULL,
    file_id uuid NOT NULL,
    content_type text NOT NULL,
    size_bytes bigint NOT NULL,
    uploaded_by_membership_id uuid,
    uploaded_by_operator_person_id uuid,
    uploaded_at timestamptz NOT NULL,
    archived_by_membership_id uuid,
    archived_by_operator_person_id uuid,
    archived_at timestamptz,
    archive_reason text,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT identity_employee_documents_kind_check
        CHECK (kind IN ('id_proof', 'address_proof', 'pan', 'offer_letter', 'other')),
    CONSTRAINT identity_employee_documents_title_check CHECK (title <> ''),
    CONSTRAINT identity_employee_documents_size_check CHECK (size_bytes > 0),
    CONSTRAINT identity_employee_documents_uploader_check
        CHECK (num_nonnulls(uploaded_by_membership_id, uploaded_by_operator_person_id) = 1),
    CONSTRAINT identity_employee_documents_archive_check
        CHECK (num_nonnulls(archived_by_membership_id, archived_by_operator_person_id) =
               (CASE WHEN archived_at IS NULL THEN 0 ELSE 1 END)
               AND (archive_reason IS NULL) = (archived_at IS NULL))
);
CREATE UNIQUE INDEX uq_identity_employee_documents_file
    ON identity.employee_documents (tenant_id, file_id);
CREATE INDEX idx_identity_employee_documents_member
    ON identity.employee_documents (tenant_id, membership_id, uploaded_at DESC, id);

ALTER TABLE identity.employee_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE identity.employee_documents FORCE ROW LEVEL SECURITY;
CREATE POLICY identity_employee_documents_select ON identity.employee_documents FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY identity_employee_documents_insert ON identity.employee_documents FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY identity_employee_documents_update ON identity.employee_documents FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE DELETE ON identity.employee_documents FROM leadkart_app;
        GRANT SELECT, INSERT, UPDATE ON identity.employee_documents TO leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while a document exists.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM identity.employee_documents) THEN
        RAISE EXCEPTION 'migration 20261231900506 down: employee documents exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

DROP TABLE IF EXISTS identity.employee_documents;
-- +goose StatementEnd
