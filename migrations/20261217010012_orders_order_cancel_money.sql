-- Apply credit, customers (plan 2 Task 9): cancelling with money on it is one step, and the person decides (spec
-- "Cancelling with money on it", owner 2026-12-15); a token receipt's cancel carries the person's choice for its order,
-- and the order's step records how it ended.
--
--   * orders.orders.cancel_money: what the cancel did with the money on the order, the person's choice: keep_as_advance
--     (credit to apply) or refund. NULL while the order stands, and for a cancel with no money on the order. The cancel's
--     settlement moves the money by it (Task 10). Not unique, so an order write stays a non-key update (lock rule R3).
--   * orders.receipt_order_effects: the decision ledger of a receipt cancel's order step (the receipt-cancel saga, ADR
--     0086). A token receipt's cancel names what its order does (back to quotation, keep, cancel it too, or nothing left
--     to choose); the order applies it in its own transaction, by orders.receipt_cancelled.v1, and records the outcome
--     here in that transaction: applied, or failed with why (order_moved_on: it moved on in the race window;
--     money_changed: the money on it changed after the person was asked) and the order's state then. One row per receipt
--     (the key), so a redelivery finds it and does nothing. Written once, never changed or deleted: no UPDATE or DELETE
--     policy, and the grants-only migration 20261217010013 takes the role's UPDATE and DELETE away.
--
-- The foreign keys name the order and the receipt in this schema. The insert runs under the order's row lock (O); its key
-- on the receipt takes KEY SHARE on the receipt row, which no money writer's FOR NO KEY UPDATE blocks (lock rule R3).
-- Pre-launch: no backfill (a development database is recreated).

-- +goose Up
-- +goose StatementBegin

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.orders
    ADD COLUMN cancel_money text NULL CHECK (cancel_money IN ('keep_as_advance', 'refund')),
    -- only a cancelled order says what its cancel did with the money
    ADD CONSTRAINT orders_orders_cancel_money_cancelled_check CHECK (cancel_money IS NULL OR state = 'cancelled');

CREATE TABLE orders.receipt_order_effects (
    tenant_id   uuid        NOT NULL,
    receipt_id  uuid        NOT NULL,
    order_id    uuid        NOT NULL,
    status      text        NOT NULL CHECK (status IN ('applied', 'failed')),
    reason      text        NOT NULL DEFAULT '' CHECK (reason IN ('', 'order_moved_on', 'money_changed')),
    -- the order's state once the step ran (a failed step leaves it as it found it)
    order_state text        NOT NULL CHECK (order_state IN ('quotation_draft', 'quotation_approved', 'token_paid', 'confirmed', 'packed',
                                                            'invoiced', 'dispatching', 'dispatched', 'delivered', 'complete', 'cancelled')),
    occurred_at timestamptz NOT NULL,
    -- the membership the step moved the order with: the cancel's actor (an operator's session membership included)
    created_by_membership_id uuid NOT NULL,
    PRIMARY KEY (tenant_id, receipt_id),
    -- a failed step says why, an applied one does not
    CONSTRAINT orders_receipt_order_effects_reason_check CHECK ((status = 'failed') = (reason <> '')),
    CONSTRAINT fk_orders_receipt_order_effects_order FOREIGN KEY (tenant_id, order_id) REFERENCES orders.orders (tenant_id, id),
    CONSTRAINT fk_orders_receipt_order_effects_receipt FOREIGN KEY (tenant_id, receipt_id) REFERENCES orders.receipts (tenant_id, id)
);

-- the order read's failed steps (receipt_effects)
CREATE INDEX idx_orders_receipt_order_effects_order ON orders.receipt_order_effects (tenant_id, order_id);

ALTER TABLE orders.receipt_order_effects ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.receipt_order_effects FORCE  ROW LEVEL SECURITY;

-- written once, never changed or deleted: no UPDATE or DELETE policy
CREATE POLICY orders_receipt_order_effects_select ON orders.receipt_order_effects
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_receipt_order_effects_insert ON orders.receipt_order_effects
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.receipt_order_effects IS
    'How a token receipt cancel''s order step ended (the receipt-cancel saga): applied, or failed with why (order_moved_on, money_changed) and the order''s state then. One row per receipt, written in the order''s transaction; a redelivery finds it. Never changed or deleted.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- A rollback never destroys business records (ADR 0071): it refuses while an outcome is recorded or a cancel says what
-- it did with the money (roll forward instead). is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.receipt_order_effects) THEN
        RAISE EXCEPTION 'migration 20261217010012 down: receipt cancels'' order steps are recorded (roll forward instead)';
    END IF;
    IF EXISTS (SELECT 1 FROM orders.orders WHERE cancel_money IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261217010012 down: an order''s cancel names its money choice (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

DROP TABLE orders.receipt_order_effects;

ALTER TABLE orders.orders
    DROP CONSTRAINT orders_orders_cancel_money_cancelled_check,
    DROP COLUMN cancel_money;

-- +goose StatementEnd
