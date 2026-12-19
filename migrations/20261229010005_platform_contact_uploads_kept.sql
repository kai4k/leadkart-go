-- A bulk upload is a business record, never deleted (ADR 0071). The platform schema's default privileges hand the application role
-- DELETE on every new table, so this takes it away; pg.TablePrivilegeExceptions pins what the uploads keep.
-- A migration of its own, apart from the one that creates the table, so the repair that re-runs the base grants can run this Up block
-- after them. IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE DELETE ON platform.contact_uploads FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT DELETE ON platform.contact_uploads TO leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd
