-- Cheque register (backlog receivables, design cheque-deposits-design.md, approach B).
--
-- A cheque is an instrument with a life before it is money: in hand, deposited, then cleared
-- or bounced. It is kept beside orders.payments, never inside it. A payment row is written
-- only when the cheque clears (one per allocation), so "received" stays money that is real.
-- A cheque's allocations name the orders it pays; the receivable shows the allocated amount
-- of cheques still in hand or deposited as in_cheques_paise (it is not subtracted from what
-- is owed). Nothing is deleted: a cheque handed back is state `returned`.
-- Nothing is live, so no backfill.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE orders.cheques (
    id                       uuid        NOT NULL,
    tenant_id                uuid        NOT NULL,
    customer_lead_id         uuid        NOT NULL,
    cheque_number            text        NOT NULL CHECK (cheque_number ~ '^[0-9]{6}$'),
    drawee_bank              text        NOT NULL CHECK (length(btrim(drawee_bank)) BETWEEN 1 AND 100),
    -- lower(btrim(drawee_bank)): the duplicate guard compares banks without case or spacing.
    drawee_key               text        NOT NULL,
    drawee_ifsc              text        NOT NULL DEFAULT '' CHECK (drawee_ifsc = '' OR drawee_ifsc ~ '^[A-Z]{4}0[A-Z0-9]{6}$'),
    drawee_micr              text        NOT NULL DEFAULT '' CHECK (drawee_micr = '' OR drawee_micr ~ '^[0-9]{9}$'),
    drawer_name              text        NOT NULL CHECK (length(btrim(drawer_name)) BETWEEN 1 AND 150),
    amount_paise             bigint      NOT NULL CHECK (amount_paise > 0),
    cheque_date              date        NOT NULL,
    received_on              date        NOT NULL,
    state                    text        NOT NULL CHECK (state IN ('in_hand','deposited','cleared','bounced','returned')),
    presentations            int         NOT NULL DEFAULT 1 CHECK (presentations >= 1),
    deposited_on             date        NULL,
    cleared_on               date        NULL,
    bounced_on               date        NULL,
    returned_on              date        NULL,
    returned_reason          text        NOT NULL DEFAULT '' CHECK (length(returned_reason) <= 300),
    notes                    text        NOT NULL DEFAULT '' CHECK (length(notes) <= 500),
    created_by_membership_id uuid        NOT NULL,
    recorded_at              timestamptz NOT NULL,
    updated_at              timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, id)
);

-- A cheque number is unique per bank among cheques still in play; a returned one frees it.
CREATE UNIQUE INDEX uq_orders_cheques_active_number
    ON orders.cheques (tenant_id, drawee_key, cheque_number)
    WHERE state <> 'returned';
-- "Due to deposit" and "going stale" are computed at read time from this index.
CREATE INDEX idx_orders_cheques_in_hand_date
    ON orders.cheques (tenant_id, cheque_date, id)
    WHERE state = 'in_hand';
CREATE INDEX idx_orders_cheques_tenant_state
    ON orders.cheques (tenant_id, state, cheque_date DESC, id DESC);
CREATE INDEX idx_orders_cheques_customer
    ON orders.cheques (tenant_id, customer_lead_id, cheque_date DESC, id DESC);

CREATE TABLE orders.cheque_allocations (
    tenant_id     uuid   NOT NULL,
    cheque_id     uuid   NOT NULL,
    order_id      uuid   NOT NULL,
    amount_paise  bigint NOT NULL CHECK (amount_paise > 0),
    created_by_membership_id uuid NOT NULL,
    PRIMARY KEY (tenant_id, cheque_id, order_id),
    FOREIGN KEY (tenant_id, cheque_id) REFERENCES orders.cheques (tenant_id, id),
    FOREIGN KEY (tenant_id, order_id)  REFERENCES orders.orders  (tenant_id, id)
);
CREATE INDEX idx_orders_cheque_allocations_order
    ON orders.cheque_allocations (tenant_id, order_id);

-- One row per bounce of a cheque. It stores facts only; the s.138 deadlines are derived.
CREATE TABLE orders.cheque_returns (
    id                    uuid        NOT NULL,
    tenant_id             uuid        NOT NULL,
    cheque_id             uuid        NOT NULL,
    presentation          int         NOT NULL CHECK (presentation >= 1),
    reason                text        NOT NULL CHECK (reason IN (
                              'insufficient_funds','exceeds_arrangement','payment_stopped',
                              'account_closed','signature_mismatch','technical')),
    s138_eligible         boolean     NOT NULL,
    memo_received_on      date        NOT NULL,
    bank_charge_paise     bigint      NOT NULL DEFAULT 0 CHECK (bank_charge_paise >= 0),
    customer_charge_paise bigint      NOT NULL DEFAULT 0 CHECK (customer_charge_paise >= 0),
    notice_sent_on        date        NULL,
    notice_served_on      date        NULL,
    settled_on            date        NULL,
    complaint_filed_on    date        NULL,
    created_by_membership_id uuid     NOT NULL,
    recorded_at           timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, cheque_id, presentation),
    FOREIGN KEY (tenant_id, cheque_id) REFERENCES orders.cheques (tenant_id, id)
);

ALTER TABLE orders.payments
    ADD COLUMN cheque_id uuid NULL;
-- One payment per cheque per order.
CREATE UNIQUE INDEX uq_orders_payments_cheque_order
    ON orders.payments (tenant_id, cheque_id, order_id)
    WHERE cheque_id IS NOT NULL;

ALTER TABLE orders.receivables
    ADD COLUMN in_cheques_paise bigint NOT NULL DEFAULT 0 CHECK (in_cheques_paise >= 0);

ALTER TABLE orders.cheques ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.cheques FORCE  ROW LEVEL SECURITY;
CREATE POLICY orders_cheques_select ON orders.cheques
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_cheques_insert ON orders.cheques
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_cheques_update ON orders.cheques
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE orders.cheque_allocations ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.cheque_allocations FORCE  ROW LEVEL SECURITY;
CREATE POLICY orders_cheque_allocations_select ON orders.cheque_allocations
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_cheque_allocations_insert ON orders.cheque_allocations
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_cheque_allocations_delete ON orders.cheque_allocations
    FOR DELETE USING (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE orders.cheque_returns ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.cheque_returns FORCE  ROW LEVEL SECURITY;
CREATE POLICY orders_cheque_returns_select ON orders.cheque_returns
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_cheque_returns_insert ON orders.cheque_returns
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_cheque_returns_update ON orders.cheque_returns
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.cheques IS
    'The cheque register: an instrument with a life (in_hand, deposited, cleared, bounced, returned) before it is money. A payment row is written at clearance, one per allocation.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE orders.receivables DROP COLUMN IF EXISTS in_cheques_paise;
DROP INDEX IF EXISTS orders.uq_orders_payments_cheque_order;
ALTER TABLE orders.payments DROP COLUMN IF EXISTS cheque_id;
DROP TABLE IF EXISTS orders.cheque_returns;
DROP TABLE IF EXISTS orders.cheque_allocations;
DROP TABLE IF EXISTS orders.cheques;

-- +goose StatementEnd
