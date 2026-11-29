-- Deposit slips, token allocation and a bounce after clearance (backlog receivables, design
-- cheque-deposits-design.md). Nothing is live, so no backfill.
--
--   * A deposit slip batches in-hand cheques for one bank account (DS-0001 from the document
--     number sequences). Depositing the slip deposits every cheque on it.
--   * A payment kind `cheque_return` reverses a cleared cheque that comes back late: it counts
--     negative, like a refund. A cheque can clear more than once (bounce, re-present, clear), so a
--     payment names the presentation of the cheque that wrote it.
--
-- The two DROP CONSTRAINT statements only WIDEN a closed list (one more document kind, one more
-- payment kind): the Orders ledger and its closed catalogues are ADR 0063, the cheque register extends
-- them additively. Nothing a row already holds becomes invalid.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE orders.document_number_sequences DROP CONSTRAINT document_number_sequences_kind_check;
ALTER TABLE orders.document_number_sequences
    ADD CONSTRAINT document_number_sequences_kind_check CHECK (kind IN ('quotation', 'sales_order', 'deposit_slip'));

ALTER TABLE orders.payments DROP CONSTRAINT payments_kind_check;
ALTER TABLE orders.payments
    ADD CONSTRAINT payments_kind_check CHECK (kind IN ('token', 'full', 'refund', 'cheque_return'));
ALTER TABLE orders.payments
    ADD COLUMN cheque_presentation int NULL CHECK (cheque_presentation >= 1);
DROP INDEX orders.uq_orders_payments_cheque_order;
CREATE UNIQUE INDEX uq_orders_payments_cheque_order
    ON orders.payments (tenant_id, cheque_id, order_id, kind, cheque_presentation)
    WHERE cheque_id IS NOT NULL;

CREATE TABLE orders.deposit_slips (
    id                       uuid        NOT NULL,
    tenant_id                uuid        NOT NULL,
    number_seq               bigint      NOT NULL CHECK (number_seq > 0),
    -- the company bank account the slip is paid into; its label is kept so the slip prints as it was
    bank_account_id          uuid        NOT NULL,
    bank_label               text        NOT NULL CHECK (length(btrim(bank_label)) BETWEEN 1 AND 200),
    state                    text        NOT NULL CHECK (state IN ('draft', 'deposited')),
    deposit_on               date        NULL,
    created_by_membership_id uuid        NOT NULL,
    created_at               timestamptz NOT NULL,
    updated_at               timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, number_seq)
);
CREATE INDEX idx_orders_deposit_slips_list
    ON orders.deposit_slips (tenant_id, created_at DESC, id DESC);

CREATE TABLE orders.deposit_slip_cheques (
    tenant_id                uuid        NOT NULL,
    slip_id                  uuid        NOT NULL,
    cheque_id                uuid        NOT NULL,
    amount_paise             bigint      NOT NULL CHECK (amount_paise > 0),
    -- true while the slip is a draft: a cheque is on at most one open slip
    draft                    boolean     NOT NULL,
    created_by_membership_id uuid        NOT NULL,
    PRIMARY KEY (tenant_id, slip_id, cheque_id),
    FOREIGN KEY (tenant_id, slip_id)   REFERENCES orders.deposit_slips (tenant_id, id),
    FOREIGN KEY (tenant_id, cheque_id) REFERENCES orders.cheques (tenant_id, id)
);
CREATE UNIQUE INDEX uq_orders_deposit_slip_cheques_open
    ON orders.deposit_slip_cheques (tenant_id, cheque_id)
    WHERE draft;
CREATE INDEX idx_orders_deposit_slip_cheques_cheque
    ON orders.deposit_slip_cheques (tenant_id, cheque_id);

ALTER TABLE orders.deposit_slips ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.deposit_slips FORCE  ROW LEVEL SECURITY;
CREATE POLICY orders_deposit_slips_select ON orders.deposit_slips
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_deposit_slips_insert ON orders.deposit_slips
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_deposit_slips_update ON orders.deposit_slips
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE orders.deposit_slip_cheques ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.deposit_slip_cheques FORCE  ROW LEVEL SECURITY;
CREATE POLICY orders_deposit_slip_cheques_select ON orders.deposit_slip_cheques
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_deposit_slip_cheques_insert ON orders.deposit_slip_cheques
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_deposit_slip_cheques_update ON orders.deposit_slip_cheques
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_deposit_slip_cheques_delete ON orders.deposit_slip_cheques
    FOR DELETE USING (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.deposit_slips IS
    'A bank deposit slip (DS-0001): the in-hand cheques paid into one company bank account on one day.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS orders.deposit_slip_cheques;
DROP TABLE IF EXISTS orders.deposit_slips;
DROP INDEX IF EXISTS orders.uq_orders_payments_cheque_order;
CREATE UNIQUE INDEX uq_orders_payments_cheque_order
    ON orders.payments (tenant_id, cheque_id, order_id)
    WHERE cheque_id IS NOT NULL;
ALTER TABLE orders.payments DROP COLUMN IF EXISTS cheque_presentation;
ALTER TABLE orders.payments DROP CONSTRAINT payments_kind_check;
ALTER TABLE orders.payments ADD CONSTRAINT payments_kind_check CHECK (kind IN ('token', 'full', 'refund'));
ALTER TABLE orders.document_number_sequences DROP CONSTRAINT document_number_sequences_kind_check;
ALTER TABLE orders.document_number_sequences
    ADD CONSTRAINT document_number_sequences_kind_check CHECK (kind IN ('quotation', 'sales_order'));

-- +goose StatementEnd
