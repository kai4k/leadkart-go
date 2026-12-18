-- Try again of a stalled stock release (fix wave 2, F2): the order keeps what its first ask to Inventory said.
--
-- A stock release waits for Inventory's answer in stock_release_request_id / stock_release_requested_at (ADR 0086). When
-- the answer does not come the order read says stalled and the person may try again: the order publishes
-- orders.order_reopened.v1 again under the same release request, with the facts of the first ask (the state the order
-- was in, the reservation it voids, when and by whom it went back). Those facts are kept here while the release waits,
-- and only then. Pre-launch: no backfill (a development database is recreated).

-- +goose Up
-- +goose StatementBegin

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.orders
    ADD COLUMN stock_release_prior_state            text        NULL,
    ADD COLUMN stock_release_reservation_request_id uuid        NULL,
    ADD COLUMN stock_release_reopened_at            timestamptz NULL,
    ADD COLUMN stock_release_reopened_by_membership_id uuid     NULL,
    ADD CONSTRAINT orders_orders_stock_release_ask_check
        CHECK ((stock_release_request_id IS NULL) = (stock_release_reopened_at IS NULL)
           AND (stock_release_request_id IS NULL) = (stock_release_prior_state IS NULL)
           AND (stock_release_request_id IS NULL) = (stock_release_reopened_by_membership_id IS NULL));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.orders WHERE stock_release_request_id IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261227010014 down: an order waits for its stock release (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.orders
    DROP CONSTRAINT orders_orders_stock_release_ask_check,
    DROP COLUMN stock_release_reopened_by_membership_id,
    DROP COLUMN stock_release_reopened_at,
    DROP COLUMN stock_release_reservation_request_id,
    DROP COLUMN stock_release_prior_state;

-- +goose StatementEnd
