-- LeadKart Go — employee documents are never deleted (ADR 0071): keep DELETE revoked after any
-- later blanket grant (registered in internal/common/pg/privileges.go).

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE DELETE ON identity.employee_documents FROM leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
