-- PBI-83: an invoice line keeps the maker of each batch it ships (Drugs Rules 65(5)), so the copy of the held
-- batches carries it. Pre-launch, so nothing is filled: a database holding such rows is recreated.

-- +goose Up
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.order_batch_allocations ADD COLUMN manufacturer_name text NOT NULL;

-- +goose Down
SET LOCAL lock_timeout = '5s';
LOCK TABLE orders.order_batch_allocations IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.order_batch_allocations) THEN
        RAISE EXCEPTION 'cannot roll back: held batches keep their maker, which would be lost';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END $$;
-- +goose StatementEnd
ALTER TABLE orders.order_batch_allocations DROP COLUMN manufacturer_name;
