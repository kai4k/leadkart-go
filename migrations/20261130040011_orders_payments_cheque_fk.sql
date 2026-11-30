-- A payment a cheque's clearance (or its late return) wrote names that cheque: the design calls it a
-- nullable FK, and migration 040002 added the column without one (review RCV-M8). Composite on the
-- tenant like every other orders key. Nothing is live, so no row can break it.
-- (The Down's DROP CONSTRAINT only removes what this Up adds; the Orders ledger is ADR 0063.)

-- +goose Up
-- +goose StatementBegin

ALTER TABLE orders.payments
    ADD CONSTRAINT fk_orders_payments_cheque
        FOREIGN KEY (tenant_id, cheque_id) REFERENCES orders.cheques (tenant_id, id);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE orders.payments DROP CONSTRAINT IF EXISTS fk_orders_payments_cheque;

-- +goose StatementEnd
