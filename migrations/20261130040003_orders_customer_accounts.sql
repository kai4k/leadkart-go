-- Customer accounts and the credit gate (backlog receivables, design invoice-due-dates-design.md).
--
-- A customer account holds the credit terms, the credit limit and the hold mode the company
-- agreed with one customer lead. NULL terms or limit mean the company default; no row at all means
-- every default (the Initial() pattern), so nothing is written until a person sets something.
-- Every change appends a history row (INSERT/SELECT only, the ADR 0070 D4 precedent).
-- The order snapshots the credit terms it was confirmed under and records an override.
-- Nothing is live, so no backfill.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE orders.customer_accounts (
    tenant_id        uuid        NOT NULL,
    customer_lead_id uuid        NOT NULL,
    terms_days       int         NULL CHECK (terms_days BETWEEN 0 AND 365),
    limit_paise      bigint      NULL CHECK (limit_paise >= 0),
    hold             text        NOT NULL DEFAULT 'auto' CHECK (hold IN ('auto','on','off')),
    hold_reason      text        NOT NULL DEFAULT '' CHECK (length(hold_reason) <= 300),
    version          bigint      NOT NULL CHECK (version >= 1),
    created_by_membership_id uuid NOT NULL,
    updated_by_membership_id uuid NOT NULL,
    updated_at       timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, customer_lead_id)
);

CREATE TABLE orders.customer_account_history (
    id               uuid        NOT NULL,
    tenant_id        uuid        NOT NULL,
    customer_lead_id uuid        NOT NULL,
    version          bigint      NOT NULL,
    terms_days       int         NULL,
    limit_paise      bigint      NULL,
    hold             text        NOT NULL,
    hold_reason      text        NOT NULL DEFAULT '',
    reason           text        NOT NULL CHECK (length(btrim(reason)) BETWEEN 1 AND 300),
    created_by_membership_id uuid NOT NULL,
    changed_at       timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, id)
);
CREATE INDEX idx_orders_customer_account_history_lead
    ON orders.customer_account_history (tenant_id, customer_lead_id, changed_at DESC, id DESC);

ALTER TABLE orders.orders
    ADD COLUMN credit_terms_days            int         NULL CHECK (credit_terms_days BETWEEN 0 AND 365),
    ADD COLUMN credit_override_by_membership_id uuid    NULL,
    ADD COLUMN credit_override_reason       text        NULL CHECK (credit_override_reason IS NULL OR length(btrim(credit_override_reason)) BETWEEN 1 AND 300),
    ADD COLUMN credit_override_at           timestamptz NULL;

-- The scan job's dedup lives on the receivable: the highest tier it has alerted for (due_soon,
-- due_today, overdue) and the day it last did. An extension of the due date resets both.
ALTER TABLE orders.receivables
    ADD COLUMN alert_tier text NULL CHECK (alert_tier IN ('due_soon', 'due_today', 'overdue')),
    ADD COLUMN alert_on   date NULL;

-- The gate reads one customer's exposure inside the confirm transaction: open receivables ... The customer
-- leads the key, and the index is not partial: the receivables list and the Home totals read a company's
-- open rows through their own partial index (by due date; 040007 dropped the by-issue one), and an index they could use for
-- `tenant_id = ?` alone would compete with those plans. A customer's invoices are a handful.
CREATE INDEX idx_orders_receivables_customer
    ON orders.receivables (customer_lead_id, tenant_id, invoice_id);
-- ... and orders confirmed but not yet invoiced.
CREATE INDEX idx_orders_orders_customer_unbilled
    ON orders.orders (tenant_id, customer_lead_id)
    WHERE state IN ('confirmed', 'packed');

ALTER TABLE orders.customer_accounts ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.customer_accounts FORCE  ROW LEVEL SECURITY;
CREATE POLICY orders_customer_accounts_select ON orders.customer_accounts
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_customer_accounts_insert ON orders.customer_accounts
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_customer_accounts_update ON orders.customer_accounts
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE orders.customer_account_history ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.customer_account_history FORCE  ROW LEVEL SECURITY;
CREATE POLICY orders_customer_account_history_select ON orders.customer_account_history
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_customer_account_history_insert ON orders.customer_account_history
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.customer_accounts IS
    'Credit terms, limit and hold per customer lead. NULL = the company default; no row = all defaults.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE orders.receivables DROP COLUMN IF EXISTS alert_on, DROP COLUMN IF EXISTS alert_tier;
DROP INDEX IF EXISTS orders.idx_orders_orders_customer_unbilled;
DROP INDEX IF EXISTS orders.idx_orders_receivables_customer;
ALTER TABLE orders.orders
    DROP COLUMN IF EXISTS credit_override_at,
    DROP COLUMN IF EXISTS credit_override_reason,
    DROP COLUMN IF EXISTS credit_override_by_membership_id,
    DROP COLUMN IF EXISTS credit_terms_days;
DROP TABLE IF EXISTS orders.customer_account_history;
DROP TABLE IF EXISTS orders.customer_accounts;

-- +goose StatementEnd
