-- Apply credit, customers (plan 2 Task 2): an order names the money that paid its token. A money write never moves an
-- order (one aggregate per transaction, owner 2026-12-15); the order takes its token in its own transaction, reacting
-- to an event, and remembers which money it took, so a redelivery is known and a second token is refused:
--
--   * token_receipt_id: the receipt earmarked to the order that paid it (the token saga), or NULL;
--   * token_payment_id: the full payment a cleared cheque line wrote (orders.order_paid_by_cheque.v1), or NULL.
--
-- At most one is set. Both NULL is an order with no token yet, or one taken by hand on the retiring token route. The
-- foreign keys are tenant-scoped, as every orders reference. Neither column is unique: a unique index on a column
-- UpdateOrder writes would make an order write a key update, which waits for the KEY SHARE a money row's foreign key
-- takes on its order (the plan's lock rule R3).

-- +goose Up
-- +goose StatementBegin

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.orders
    ADD COLUMN token_receipt_id uuid NULL,
    ADD COLUMN token_payment_id uuid NULL,
    ADD CONSTRAINT orders_orders_one_token_ref_check CHECK (num_nonnulls(token_receipt_id, token_payment_id) <= 1),
    ADD CONSTRAINT fk_orders_orders_token_receipt
        FOREIGN KEY (tenant_id, token_receipt_id) REFERENCES orders.receipts (tenant_id, id),
    ADD CONSTRAINT fk_orders_orders_token_payment
        FOREIGN KEY (tenant_id, token_payment_id) REFERENCES orders.payments (tenant_id, id);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

SET LOCAL lock_timeout = '5s';

-- The columns are a reference, not a business record: an order keeps its state and its money without them.
ALTER TABLE orders.orders
    DROP CONSTRAINT fk_orders_orders_token_payment,
    DROP CONSTRAINT fk_orders_orders_token_receipt,
    DROP CONSTRAINT orders_orders_one_token_ref_check,
    DROP COLUMN token_payment_id,
    DROP COLUMN token_receipt_id;

-- +goose StatementEnd
