-- +goose Up
-- +goose StatementBegin
-- PBI-94: manual stock in and out wait for a second person. The type CHECK is dropped and re-added only to
-- widen the allowed set; no data is deleted (ADR 0070).
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.stock_change_requests
    DROP CONSTRAINT stock_change_requests_type_check,
    ADD CONSTRAINT stock_change_requests_type_check
        CHECK (type IN ('inbound', 'outbound', 'write_off', 'adjustment', 'rebatch'));

COMMENT ON TABLE inventory.stock_change_requests IS
    'Manual stock movements awaiting a second person. Never deleted; tenant-scoped, FORCE RLS.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM inventory.stock_change_requests WHERE type IN ('inbound', 'outbound')) THEN
        RAISE EXCEPTION 'stock in or out requests exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END $$;

ALTER TABLE inventory.stock_change_requests
    DROP CONSTRAINT stock_change_requests_type_check,
    ADD CONSTRAINT stock_change_requests_type_check CHECK (type IN ('write_off', 'adjustment', 'rebatch')) NOT VALID;
-- +goose StatementEnd
