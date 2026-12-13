-- LeadKart Go — privileges of the application role on Inventory's saga decision ledger (design X4E §1).
--
-- The inventory schema's default privileges give every new table SELECT, INSERT, UPDATE and DELETE.
-- A stock request is decided once and never rewritten or deleted, so inventory.stock_requests is
-- SELECT, INSERT (pg.TablePrivilegeExceptions pins it).
--
-- IDEMPOTENT; a NO-OP where the role does not exist. It only grants and revokes, so the production
-- repair (docs/deploy/production-checklist.md) re-runs its Up block as it is.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        RAISE NOTICE 'role leadkart_app does not exist: inventory stock_requests grants skipped';
        RETURN;
    END IF;
    GRANT SELECT, INSERT ON inventory.stock_requests TO leadkart_app;
    REVOKE UPDATE, DELETE ON inventory.stock_requests FROM leadkart_app;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        RETURN;
    END IF;
    GRANT UPDATE, DELETE ON inventory.stock_requests TO leadkart_app;
END
$$;
-- +goose StatementEnd
