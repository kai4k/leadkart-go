-- Contacts and licences are deactivated, never deleted (ADR 0071): takes DELETE from the application role.
-- A migration of its own so the base-grant repair can re-run it. IDEMPOTENT; a NO-OP without the role.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE DELETE ON crm.lead_contacts FROM leadkart_app;
        REVOKE DELETE ON crm.lead_licences FROM leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT DELETE ON crm.lead_contacts TO leadkart_app;
        GRANT DELETE ON crm.lead_licences TO leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd
