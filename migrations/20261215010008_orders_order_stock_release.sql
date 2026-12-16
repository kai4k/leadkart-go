-- Apply credit, customers (plan 2 Task 8): an order sent back to quotation releases its stock by saga (ADR 0086).
--
-- A confirmed or packed order whose token money is taken away may go back to quotation_approved. The order does not
-- touch Inventory's schema: it publishes orders.order_reopened.v1, Inventory releases the order's hold in its own
-- transaction and answers inventory.order_stock_released.v1, and the order waits for that answer before a confirm may
-- run again (a reserve of the reconfirm must never meet the hold the release drains).
--
--   * reservation_request_id: the request the confirm asked Inventory to reserve the order's stock under (minted by the
--     confirm). Inventory decides each request once, so a redelivered or replayed confirm reserves nothing again; the
--     reopen names it so Inventory voids it when its reserve has not run yet. NULL before a confirm and after a reopen.
--   * stock_release_request_id, stock_release_requested_at: the release a reopen asked for, and when; set until
--     Inventory answers it. Pending is visible on the order read and reads stalled past messaging.SagaStalled (ADR 0086
--     §5); it never times out.
--
-- Neither request column is unique: a unique index on a column UpdateOrder writes would make an order write a key
-- update (the plan's lock rule R3). Pre-launch: no backfill (a development database is recreated).

-- +goose Up
-- +goose StatementBegin

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.orders
    ADD COLUMN reservation_request_id     uuid        NULL,
    ADD COLUMN stock_release_request_id   uuid        NULL,
    ADD COLUMN stock_release_requested_at timestamptz NULL,
    -- a release waiting for its answer names when it was asked (the stall clock), and only then
    ADD CONSTRAINT orders_orders_stock_release_asked_check
        CHECK ((stock_release_request_id IS NULL) = (stock_release_requested_at IS NULL));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- A release still waiting for Inventory's answer is a saga in flight: dropping it would let the order confirm against a
-- hold that is still being drained. The Down refuses while one waits (roll forward instead). is_platform lets the check
-- see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.orders WHERE stock_release_request_id IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261215010008 down: an order waits for its stock release (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.orders
    DROP CONSTRAINT orders_orders_stock_release_asked_check,
    DROP COLUMN stock_release_requested_at,
    DROP COLUMN stock_release_request_id,
    DROP COLUMN reservation_request_id;

-- +goose StatementEnd
