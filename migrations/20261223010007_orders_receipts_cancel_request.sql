-- AC3b part 3: a cancelled receipt keeps its word to its order (the person's choice, what they were shown, how a refund is
-- paid, and the member the order's step moves the order with), in the same change as the cancel, so "Try again" of a cancel
-- the order has not answered sends the same word again (ADR 0086 section 5). cancel_requested_at is when it was last sent:
-- the cancel's moment, or a retry's (the stall clock).
-- Written together by the cancel; a cancelled row without them (written outside the domain) has no word to send, so its retry is
-- refused as not pending. Nothing is backfilled (pre-launch).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.receipts
    ADD COLUMN cancel_order_request jsonb       NULL,
    ADD COLUMN cancel_requested_at  timestamptz NULL,
    ADD CONSTRAINT chk_orders_receipts_cancel_request CHECK (
        (cancel_order_request IS NULL) = (cancel_requested_at IS NULL)
        AND (cancel_requested_at IS NULL OR cancelled_at IS NOT NULL)
    );

COMMENT ON COLUMN orders.receipts.cancel_order_request IS
    'The cancel''s word to the order (actor, order_choice, order_state_seen, money, refund, money_seen_paise): what a retry of the order''s step sends again.';
COMMENT ON COLUMN orders.receipts.cancel_requested_at IS
    'When the cancel''s word to the order was last sent: the cancel''s moment, or a retry''s (the stall clock).';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS. A cancelled receipt's request would be lost: such a
-- database is recreated (pre-launch).
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.receipts WHERE cancel_order_request IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261223010007 down: cancelled receipts exist; a pre-launch database is recreated, never rewritten';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.receipts
    DROP CONSTRAINT chk_orders_receipts_cancel_request,
    DROP COLUMN cancel_requested_at,
    DROP COLUMN cancel_order_request;
-- +goose StatementEnd
