-- LeadKart Go — privileges of the application role on inventory.stock_change_requests: a request is
-- decided once and never deleted, so no DELETE.
--
-- IDEMPOTENT; a NO-OP where the role does not exist. It only grants and revokes.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        RAISE NOTICE 'role leadkart_app does not exist: inventory stock_change_requests grants skipped';
        RETURN;
    END IF;
    GRANT SELECT, INSERT, UPDATE ON inventory.stock_change_requests TO leadkart_app;
    REVOKE DELETE ON inventory.stock_change_requests FROM leadkart_app;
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
    GRANT DELETE ON inventory.stock_change_requests TO leadkart_app;
END
$$;
-- +goose StatementEnd
