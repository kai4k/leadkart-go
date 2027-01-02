-- PBI-87a: a wrong refund or cheque clearance is taken back by a second payment that names it; neither row is edited.
-- correction_round counts the reversals before a row, so the same bank reference or cheque presentation can be recorded
-- again after one (the unique indexes of the next migration). The kinds CHECK is replaced, not loosened: append-only
-- money rows are corrected by new rows (ADR 0070).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.payments
    ADD COLUMN reverses_payment_id uuid NULL,
    ADD COLUMN correction_round int NOT NULL DEFAULT 0,
    ADD CONSTRAINT fk_orders_payments_reverses FOREIGN KEY (tenant_id, reverses_payment_id)
        REFERENCES orders.payments (tenant_id, id),
    DROP CONSTRAINT orders_payments_kinds_check,
    ADD CONSTRAINT orders_payments_kinds_check CHECK (
        kind IN ('full', 'refund', 'cheque_return', 'transfer_out', 'refund_reversal')
        AND (kind IN ('refund', 'transfer_out', 'refund_reversal') OR cheque_id IS NOT NULL)
        AND (kind <> 'refund_reversal' OR reverses_payment_id IS NOT NULL));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE orders.payments
    DROP CONSTRAINT orders_payments_kinds_check,
    ADD CONSTRAINT orders_payments_kinds_check
        CHECK (kind IN ('full', 'refund', 'cheque_return', 'transfer_out') AND (kind IN ('refund', 'transfer_out') OR cheque_id IS NOT NULL)),
    DROP COLUMN correction_round,
    DROP COLUMN reverses_payment_id;
-- +goose StatementEnd
