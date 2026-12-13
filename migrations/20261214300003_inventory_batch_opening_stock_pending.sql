-- A batch row of a workbook import may carry a fractional opening stock: MARG holds loose units as
-- decimals (196.9 strips). The stock is never rounded (owner, 2026-12-14; ADR 0081, amendment "a row that
-- only lacks data lands", review I-1): the batch lands with no stock, incomplete, and the gap
-- opening_stock keeps the value as the file had it, so an admin sees what to count in. Any stock movement
-- on the batch counts the stock and clears it (batch.ApplyMovement). NULL on every other batch.
--
-- Pre-launch: no existing row is touched (no backfill). The Down refuses while any batch still waits for
-- its opening stock: dropping the column would lose the value an admin has yet to count in (roll forward
-- instead).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.batches
    ADD COLUMN opening_stock_pending text NULL
        CONSTRAINT chk_batches_opening_stock_pending_len
        CHECK (opening_stock_pending IS NULL OR char_length(opening_stock_pending) BETWEEN 1 AND 50);

COMMENT ON COLUMN inventory.batches.opening_stock_pending IS
    'The opening stock an import could not take in (a fraction, never rounded), as the file had it: the batch gap opening_stock. Cleared by the next stock movement on the batch. NULL otherwise.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM inventory.batches WHERE opening_stock_pending IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261214300003 down: a batch still waits for its opening stock (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.batches
    DROP COLUMN opening_stock_pending;
-- +goose StatementEnd
