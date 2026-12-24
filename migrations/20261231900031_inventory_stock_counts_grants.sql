-- LeadKart Go — privileges of the application role on inventory.stock_counts and its lines: a count is
-- closed, never deleted, so no DELETE.
--
-- IDEMPOTENT; a NO-OP where the role does not exist. It only grants and revokes.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        RAISE NOTICE 'role leadkart_app does not exist: inventory stock_counts grants skipped';
        RETURN;
    END IF;
    GRANT SELECT, INSERT, UPDATE ON inventory.stock_counts, inventory.stock_count_lines TO leadkart_app;
    REVOKE DELETE ON inventory.stock_counts, inventory.stock_count_lines FROM leadkart_app;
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
    GRANT DELETE ON inventory.stock_counts, inventory.stock_count_lines TO leadkart_app;
END
$$;
-- +goose StatementEnd
