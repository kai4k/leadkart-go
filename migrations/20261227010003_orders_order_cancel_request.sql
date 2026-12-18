-- AC3b B: the cancel keeps its whole request on the order, in the same change as the cancel. What was chosen for the money
-- (cancel_money, already there) and how a refund is paid are business facts; the settlement and a retry of a stalled
-- settlement both read them from the order, never from the event. Also kept: where the order was cancelled from, who cancelled
-- (the member the order moved with, an operator's session membership included, and LeadKart's operator person when staff
-- cancelled), and when the request was last sent (the stall clock; a retry restarts it, ADR 0086 section 5).
-- Pre-launch: every cancelled order is recreated with them; nothing is backfilled.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.orders
    ADD COLUMN cancel_prior_state              text        NULL,
    ADD COLUMN cancel_refund_method            text        NULL,
    ADD COLUMN cancel_refund_reference         text        NULL,
    ADD COLUMN cancel_refund_on                date        NULL,
    ADD COLUMN cancelled_by_membership_id      uuid        NULL,
    ADD COLUMN cancelled_by_operator_person_id uuid        NULL,
    ADD COLUMN cancel_requested_at             timestamptz NULL,
    ADD CONSTRAINT orders_orders_cancel_request_check CHECK (
        (cancelled_at IS NULL) = (cancel_prior_state IS NULL)
        AND (cancelled_at IS NULL) = (cancelled_by_membership_id IS NULL)
        AND (cancelled_at IS NULL) = (cancel_requested_at IS NULL)
        AND (cancelled_at IS NOT NULL OR cancelled_by_operator_person_id IS NULL)
        AND (cancel_refund_method IS NULL) = (cancel_refund_on IS NULL)
        AND (cancel_refund_reference IS NULL OR cancel_refund_method IS NOT NULL)
        AND (cancel_refund_method IS NULL OR cancel_money = 'refund')
    );

COMMENT ON COLUMN orders.orders.cancel_requested_at IS
    'When the settlement of the cancel was last asked for: the cancel''s moment, or a retry''s (the stall clock).';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS. A cancelled order's request would be lost: such a
-- database is recreated (pre-launch).
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.orders WHERE cancelled_at IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261227010003 down: cancelled orders exist; a pre-launch database is recreated, never rewritten';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.orders
    DROP CONSTRAINT orders_orders_cancel_request_check,
    DROP COLUMN cancel_requested_at,
    DROP COLUMN cancelled_by_operator_person_id,
    DROP COLUMN cancelled_by_membership_id,
    DROP COLUMN cancel_refund_on,
    DROP COLUMN cancel_refund_reference,
    DROP COLUMN cancel_refund_method,
    DROP COLUMN cancel_prior_state;
-- +goose StatementEnd
