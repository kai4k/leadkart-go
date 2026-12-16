-- Apply credit, customers (plan 2 Task 13): money received by hand is a receipt (orders.receipts, RCT-0001), never a
-- payment. The hand token route and the hand full payment retire, and orders.payments keeps only:
--
--   * full and cheque_return: a cheque's lines, written by its clearance and its bounce, each with its cheque_id;
--   * refund: money paid back on an order (POST /orders/orders/{orderId}/payments, the route stays for it);
--   * transfer_out: the cancel settlement's (method order_transfer, never on a cheque: T1's
--     orders_payments_transfer_check stays).
--
-- orders_payments_kinds_check replaces payments_kind_check: the token kind is gone and a full payment or a cheque return
-- names its cheque (the constraint is replaced, never dropped with its rows: ADR 0071). Pre-launch nothing is converted:
-- the Up refuses while a token payment or a hand full payment exists (a database is recreated), and changes nothing then.

-- +goose Up
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.payments WHERE kind = 'token' OR (kind IN ('full', 'cheque_return') AND cheque_id IS NULL)) THEN
        RAISE EXCEPTION 'migration 20261215010016 up: token or hand full payments exist; a pre-launch database is recreated, never converted';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.payments
    DROP CONSTRAINT payments_kind_check,
    ADD CONSTRAINT orders_payments_kinds_check
        CHECK (kind IN ('full', 'refund', 'cheque_return', 'transfer_out') AND (kind IN ('refund', 'transfer_out') OR cheque_id IS NOT NULL));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

-- The Down only widens what a payment may be: every row the Up allows stays allowed, so nothing is lost.
ALTER TABLE orders.payments
    DROP CONSTRAINT orders_payments_kinds_check,
    ADD CONSTRAINT payments_kind_check CHECK (kind IN ('token', 'full', 'refund', 'cheque_return', 'transfer_out'));
-- +goose StatementEnd
