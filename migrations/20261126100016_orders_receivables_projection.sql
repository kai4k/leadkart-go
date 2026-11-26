-- Home summary (web contract A-1): what customers owe, kept as a projection.
--
-- The Home's payments widgets (to collect, overdue, ageing, reminders) ask "which invoices
-- are still owed, and how much". Without a stored answer that is a sum over EVERY invoice,
-- payment and credit note the company ever wrote, on every Home load. orders.receivables
-- holds one row per invoice with what is billed, received (payments less refunds), credited
-- and the outstanding amount. It is written by the same transaction that writes the invoice,
-- a payment or a credit note (the orders adapters), recomputed for that one order from the
-- source rows, so it cannot drift. The Home reads only the rows still owed, through the
-- partial index.
--
-- Additive: a new table; nothing existing is rewritten. Nothing is live yet, so there is
-- nothing to backfill (an invoice issued before this migration has no row).

-- +goose Up
-- +goose StatementBegin

CREATE TABLE orders.receivables (
    tenant_id         uuid        NOT NULL,
    invoice_id        uuid        NOT NULL,
    order_id          uuid        NOT NULL,
    customer_lead_id  uuid        NOT NULL,
    invoice_number    text        NOT NULL,
    issued_at         timestamptz NOT NULL,
    billed_paise      bigint      NOT NULL CHECK (billed_paise >= 0),
    -- Payments received less refunds paid back, over the invoice's order.
    received_paise    bigint      NOT NULL,
    credited_paise    bigint      NOT NULL CHECK (credited_paise >= 0),
    -- billed - received - credited; may go negative (paid in advance), never shown as owed.
    outstanding_paise bigint      NOT NULL,
    updated_at        timestamptz NOT NULL DEFAULT now(),
    -- Authorship of the row is the invoice's (the membership that issued it).
    created_by_membership_id uuid NOT NULL,

    PRIMARY KEY (tenant_id, invoice_id),
    UNIQUE (tenant_id, order_id),
    FOREIGN KEY (tenant_id, invoice_id) REFERENCES orders.invoices (tenant_id, id)
);

-- The Home's reads: the invoices still owed, oldest first, for one company.
CREATE INDEX idx_orders_receivables_tenant_open_issued
    ON orders.receivables (tenant_id, issued_at, invoice_id)
    WHERE outstanding_paise > 0;

-- Payments by the day they were received: the collections week and the newest-payments list.
CREATE INDEX idx_orders_payments_tenant_received
    ON orders.payments (tenant_id, received_at DESC, id DESC);

ALTER TABLE orders.receivables ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.receivables FORCE  ROW LEVEL SECURITY;

CREATE POLICY orders_receivables_select ON orders.receivables
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_receivables_insert ON orders.receivables
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_receivables_update ON orders.receivables
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.receivables IS
    'What customers owe, one row per invoice: billed, received (payments less refunds), credited and outstanding. A projection written in the transaction of the invoice, payment or credit note that changes it; read by the Home summary.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS orders.idx_orders_payments_tenant_received;
DROP TABLE IF EXISTS orders.receivables;

-- +goose StatementEnd
