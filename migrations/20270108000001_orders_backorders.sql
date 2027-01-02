-- A short order is shipped in part (PBI-61): the units not there become a backorder, a second order of the same
-- quotation, or are dropped with who and why. A refused short order records that reason on its stock release ask.

-- +goose Up
-- +goose StatementBegin

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.orders
    ADD COLUMN backorder_of_order_id     uuid        NULL,
    ADD COLUMN reduced_by_membership_id  uuid        NULL,
    ADD COLUMN reduction_reason          text        NULL,
    ADD COLUMN reduced_at                timestamptz NULL,
    ADD COLUMN stock_release_reason      text        NULL,
    ADD CONSTRAINT orders_orders_backorder_of_fkey
        FOREIGN KEY (tenant_id, backorder_of_order_id) REFERENCES orders.orders (tenant_id, id),
    ADD CONSTRAINT orders_orders_reduction_check
        CHECK (char_length(reduction_reason) BETWEEN 1 AND 300
           AND (reduction_reason IS NULL) = (reduced_by_membership_id IS NULL)
           AND (reduction_reason IS NULL) = (reduced_at IS NULL));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.orders WHERE backorder_of_order_id IS NOT NULL OR reduced_at IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20270108000001 down: an order was split or reduced (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.orders
    DROP CONSTRAINT orders_orders_reduction_check,
    DROP CONSTRAINT orders_orders_backorder_of_fkey,
    DROP COLUMN stock_release_reason,
    DROP COLUMN reduced_at,
    DROP COLUMN reduction_reason,
    DROP COLUMN reduced_by_membership_id,
    DROP COLUMN backorder_of_order_id;

-- +goose StatementEnd
