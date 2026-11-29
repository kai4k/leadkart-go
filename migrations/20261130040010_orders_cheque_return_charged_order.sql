-- The customer's bounce charge is fixed on one order when the bounce is recorded (review RCV-I3).
-- Before this the receivable added each return's charge to the cheque's lowest-id allocated order AS THE
-- ALLOCATIONS STOOD NOW, so a cheque with no allocation charged nobody, and re-allocating a bounced cheque
-- dropped or moved the charge. Now the return names the order that owes it, and the receivable sums the
-- charges of the returns charged to its order. A charge needs an order. Nothing is live, so no backfill.
-- (The Down's DROP CONSTRAINT only removes what this Up adds; the Orders ledger is ADR 0063.)

-- +goose Up
-- +goose StatementBegin

ALTER TABLE orders.cheque_returns
    ADD COLUMN charged_order_id uuid NULL,
    ADD CONSTRAINT fk_orders_cheque_returns_charged_order
        FOREIGN KEY (tenant_id, charged_order_id) REFERENCES orders.orders (tenant_id, id),
    ADD CONSTRAINT ck_orders_cheque_returns_charge_has_order
        CHECK (customer_charge_paise = 0 OR charged_order_id IS NOT NULL);

-- the receivable refresh of one order reads the charges on it
CREATE INDEX idx_orders_cheque_returns_charged_order
    ON orders.cheque_returns (tenant_id, charged_order_id)
    WHERE charged_order_id IS NOT NULL;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS orders.idx_orders_cheque_returns_charged_order;
ALTER TABLE orders.cheque_returns
    DROP CONSTRAINT IF EXISTS ck_orders_cheque_returns_charge_has_order,
    DROP CONSTRAINT IF EXISTS fk_orders_cheque_returns_charged_order,
    DROP COLUMN IF EXISTS charged_order_id;

-- +goose StatementEnd
