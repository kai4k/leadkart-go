-- A movement made by hand and entered wrongly is reversed by a ledger row that points at it, once (PBI-87c).
-- The reversal waits for the same second person as the original; a count or stock change reuses it.
--
-- Roll forward once a reversal exists: the Down refuses.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

-- The type lists widen; no data is deleted (ADR 0070).
ALTER TABLE inventory.stock_movements
    ADD COLUMN correctable          boolean NOT NULL DEFAULT false,
    ADD COLUMN reverses_movement_id uuid    NULL,
    DROP CONSTRAINT stock_movements_type_check,
    ADD CONSTRAINT stock_movements_type_check CHECK (type IN ('inbound','outbound','adjustment','reservation','release',
        'quarantine','release_quarantine','write_off','return_to_maker','purchase_reversal',
        'rebatch_out','rebatch_in','customer_return','customer_return_quarantine','maker_return_reversal','reversal'));

ALTER TABLE inventory.stock_change_requests
    ADD COLUMN reverses_movement_id uuid NULL,
    DROP CONSTRAINT stock_change_requests_type_check,
    ADD CONSTRAINT stock_change_requests_type_check
        CHECK (type IN ('inbound', 'outbound', 'write_off', 'adjustment', 'rebatch', 'reversal')),
    ADD CONSTRAINT chk_stock_change_reverses CHECK ((type = 'reversal') = (reverses_movement_id IS NOT NULL));

-- The movements made by hand so far: approved requests, posted counts, and quarantines a member logged
-- (a re-batch's own quarantine names its request and is undone with the re-batch).
DO $$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    UPDATE inventory.stock_movements m
    SET    correctable = true
    WHERE  EXISTS (SELECT 1 FROM inventory.stock_change_requests r
                   WHERE r.tenant_id = m.tenant_id AND r.movement_id = m.id)
    OR     (m.type = 'adjustment' AND m.source_reference LIKE 'stock_count:%')
    OR     (m.type IN ('quarantine', 'release_quarantine')
            AND NOT EXISTS (SELECT 1 FROM inventory.stock_change_requests r
                            WHERE r.tenant_id = m.tenant_id AND r.id::text = m.source_reference));
    PERFORM set_config('app.is_platform', '', true);
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM inventory.stock_change_requests WHERE type = 'reversal')
       OR EXISTS (SELECT 1 FROM inventory.stock_movements WHERE type = 'reversal' OR reverses_movement_id IS NOT NULL) THEN
        RAISE EXCEPTION 'stock reversals exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END $$;

ALTER TABLE inventory.stock_change_requests
    DROP CONSTRAINT chk_stock_change_reverses,
    DROP CONSTRAINT stock_change_requests_type_check,
    ADD CONSTRAINT stock_change_requests_type_check
        CHECK (type IN ('inbound', 'outbound', 'write_off', 'adjustment', 'rebatch')) NOT VALID,
    DROP COLUMN reverses_movement_id;

ALTER TABLE inventory.stock_movements
    DROP CONSTRAINT stock_movements_type_check,
    ADD CONSTRAINT stock_movements_type_check CHECK (type IN ('inbound','outbound','adjustment','reservation','release',
        'quarantine','release_quarantine','write_off','return_to_maker','purchase_reversal',
        'rebatch_out','rebatch_in','customer_return','customer_return_quarantine','maker_return_reversal')) NOT VALID,
    DROP COLUMN correctable,
    DROP COLUMN reverses_movement_id;
-- +goose StatementEnd
