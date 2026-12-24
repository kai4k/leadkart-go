-- +goose Up
-- +goose StatementBegin
-- PBI-23: move units recorded under the wrong batch to the right one, after a second person approves.
-- The type CHECKs are dropped and re-added only to widen the allowed set; no data is deleted (ADR 0070).
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.stock_change_requests
    ADD COLUMN target_batch_id uuid NULL REFERENCES inventory.batches (id),
    DROP CONSTRAINT stock_change_requests_type_check,
    ADD CONSTRAINT stock_change_requests_type_check CHECK (type IN ('write_off', 'adjustment', 'rebatch')),
    ADD CONSTRAINT chk_stock_change_target CHECK (
        (type = 'rebatch') = (target_batch_id IS NOT NULL) AND target_batch_id IS DISTINCT FROM batch_id
    );

CREATE INDEX idx_stock_change_requests_target
    ON inventory.stock_change_requests (tenant_id, target_batch_id)
    WHERE state = 'approved' AND target_batch_id IS NOT NULL;

ALTER TABLE inventory.stock_movements
    DROP CONSTRAINT stock_movements_type_check,
    ADD CONSTRAINT stock_movements_type_check CHECK (type IN (
        'inbound', 'outbound', 'adjustment', 'reservation', 'release', 'quarantine', 'release_quarantine',
        'write_off', 'return_to_maker', 'purchase_reversal', 'rebatch_out', 'rebatch_in'
    ));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM inventory.stock_change_requests WHERE type = 'rebatch') THEN
        RAISE EXCEPTION 're-batch requests exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END $$;

DROP INDEX inventory.idx_stock_change_requests_target;
ALTER TABLE inventory.stock_change_requests
    DROP CONSTRAINT chk_stock_change_target,
    DROP CONSTRAINT stock_change_requests_type_check,
    ADD CONSTRAINT stock_change_requests_type_check CHECK (type IN ('write_off', 'adjustment')) NOT VALID,
    DROP COLUMN target_batch_id;

ALTER TABLE inventory.stock_movements
    DROP CONSTRAINT stock_movements_type_check,
    ADD CONSTRAINT stock_movements_type_check CHECK (type IN (
        'inbound', 'outbound', 'adjustment', 'reservation', 'release', 'quarantine', 'release_quarantine',
        'write_off', 'return_to_maker', 'purchase_reversal'
    )) NOT VALID;
-- +goose StatementEnd
