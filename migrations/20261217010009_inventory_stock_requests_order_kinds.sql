-- Apply credit, customers (plan 2 Task 8): an order's reservation and the release of an order sent back to quotation are
-- decided in Inventory's request ledger (inventory.stock_requests, design X4E §1).
--
--   * order_reservation: the confirm's reserve, keyed by the reservation request id the confirm mints
--     (orders.order_confirmed.v1 reservation_request_id). Done when the stock was reserved, in the reserve's own
--     transaction; a shortfall reserves nothing and writes no row. Refused order_reopened when the order went back to
--     quotation before the reserve ran: the reopen's release writes it, so the late reserve finds it decided and moves
--     nothing (F6). An order reservation sends no reply: its answer is the empty object.
--   * order_release: the release of an order sent back to quotation (orders.order_reopened.v1), keyed by its release
--     request id; always done (nothing held is a release of nothing), its answer inventory.order_stock_released.v1.
--
-- Only the kind CHECK widens; the reason stays a closed list in the domain. Pre-launch: no backfill.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.stock_requests DROP CONSTRAINT stock_requests_kind_check;
ALTER TABLE inventory.stock_requests ADD CONSTRAINT stock_requests_kind_check
    CHECK (kind IN ('order_shipment','purchase_receipt','maker_return','order_reservation','order_release'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A decided reservation or release is a business record (ADR 0071): the narrower CHECK would refuse it. The Down refuses
-- while one exists (roll forward instead). is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM inventory.stock_requests WHERE kind IN ('order_reservation','order_release')) THEN
        RAISE EXCEPTION 'migration 20261217010009 down: order reservations or releases are decided (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.stock_requests DROP CONSTRAINT stock_requests_kind_check;
ALTER TABLE inventory.stock_requests ADD CONSTRAINT stock_requests_kind_check
    CHECK (kind IN ('order_shipment','purchase_receipt','maker_return'));
-- +goose StatementEnd
