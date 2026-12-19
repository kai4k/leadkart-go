-- Sales rules W1: the advance judged when an order is confirmed.
--   advance_required_paise  the advance due at confirm, from the company's advance mode; NULL until the order is confirmed.
--   advance_waived          confirmed past a short advance, under the credit override, whose reason the row then carries.
-- Pre-launch: nothing to backfill.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE orders.orders
    ADD COLUMN advance_required_paise bigint NULL CHECK (advance_required_paise >= 0),
    ADD COLUMN advance_waived boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT orders_orders_advance_waived_check
        CHECK (NOT advance_waived OR (credit_override_reason IS NOT NULL AND credit_override_reason <> ''));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE orders.orders
    DROP CONSTRAINT IF EXISTS orders_orders_advance_waived_check,
    DROP COLUMN IF EXISTS advance_waived,
    DROP COLUMN IF EXISTS advance_required_paise;

-- +goose StatementEnd
