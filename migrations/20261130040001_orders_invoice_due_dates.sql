-- Invoice due dates (backlog receivables, design invoice-due-dates-design.md).
--
-- An invoice carries the credit terms agreed with the customer and the due date they give,
-- both written once at issue: a later change of a customer's terms never rewrites an old
-- invoice. The receivable keeps the CURRENT due date (an extension updates it, with a
-- history row), so ageing, the list and the Home read one column. Nothing is live, so there
-- is no backfill and the new columns are NOT NULL.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE orders.invoices
    ADD COLUMN terms_days int  NOT NULL CHECK (terms_days BETWEEN 0 AND 365),
    ADD COLUMN due_on     date NOT NULL;

ALTER TABLE orders.receivables
    ADD COLUMN due_on           date        NOT NULL,
    ADD COLUMN last_reminded_at timestamptz NULL;

-- The receivables list and the ageing: what is owed, by due date, for one company. The predicate is
-- spelled `>= 1` on purpose: the Home's totals read `> 0` through idx_orders_receivables_tenant_open_issued,
-- and the planner cannot prove `> 0` implies `>= 1`, so each statement has exactly one index it can use.
CREATE INDEX idx_orders_receivables_tenant_open_due
    ON orders.receivables (tenant_id, due_on, invoice_id)
    WHERE outstanding_paise >= 1;

-- One row per extension of a due date; nothing is edited or removed.
CREATE TABLE orders.invoice_due_date_changes (
    id                    uuid        NOT NULL,
    tenant_id             uuid        NOT NULL,
    invoice_id            uuid        NOT NULL,
    from_due_on           date        NOT NULL,
    to_due_on             date        NOT NULL,
    reason                text        NOT NULL CHECK (length(btrim(reason)) BETWEEN 1 AND 500),
    created_by_membership_id uuid     NOT NULL,
    changed_at            timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, invoice_id) REFERENCES orders.invoices (tenant_id, id)
);
CREATE INDEX idx_orders_due_date_changes_invoice
    ON orders.invoice_due_date_changes (tenant_id, invoice_id, changed_at);

-- One row per reminder sent to a customer about an invoice (WhatsApp, call, ...); append-only.
CREATE TABLE orders.payment_reminder_log (
    id                    uuid        NOT NULL,
    tenant_id             uuid        NOT NULL,
    invoice_id            uuid        NOT NULL,
    channel               text        NOT NULL CHECK (channel IN ('whatsapp','call','email','visit','other')),
    note                  text        NOT NULL DEFAULT '' CHECK (length(note) <= 500),
    created_by_membership_id uuid     NOT NULL,
    reminded_at           timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, invoice_id) REFERENCES orders.invoices (tenant_id, id)
);
CREATE INDEX idx_orders_payment_reminder_log_invoice
    ON orders.payment_reminder_log (tenant_id, invoice_id, reminded_at DESC);

ALTER TABLE orders.invoice_due_date_changes ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.invoice_due_date_changes FORCE  ROW LEVEL SECURITY;
CREATE POLICY orders_due_date_changes_select ON orders.invoice_due_date_changes
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_due_date_changes_insert ON orders.invoice_due_date_changes
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE orders.payment_reminder_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.payment_reminder_log FORCE  ROW LEVEL SECURITY;
CREATE POLICY orders_payment_reminder_log_select ON orders.payment_reminder_log
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_payment_reminder_log_insert ON orders.payment_reminder_log
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON COLUMN orders.invoices.due_on IS
    'The printed due date: invoice business date plus terms_days, written at issue and never changed. An extension lives in invoice_due_date_changes and receivables.due_on.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS orders.payment_reminder_log;
DROP TABLE IF EXISTS orders.invoice_due_date_changes;
DROP INDEX IF EXISTS orders.idx_orders_receivables_tenant_open_due;
ALTER TABLE orders.receivables DROP COLUMN IF EXISTS last_reminded_at, DROP COLUMN IF EXISTS due_on;
ALTER TABLE orders.invoices DROP COLUMN IF EXISTS due_on, DROP COLUMN IF EXISTS terms_days;

-- +goose StatementEnd
