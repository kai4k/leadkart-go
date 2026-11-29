-- Sales credit and the sales ledger (sales-targets-design.md section 4).
--
-- seller_membership_id on an order is the member who gets the credit for it: the customer
-- lead's assignee when the order is created, never recomputed (the office often keys a rep's
-- order, so created_by is the wrong person). The ledger starts empty (no backfill of past
-- invoices).
--
-- orders.sales_ledger is a projection, like orders.receivables: one row per invoice line and
-- one per credit note (negative, the pre-tax share of the credit), written in the transaction
-- that issues the document. It makes "what did this member bill in this window" one indexed
-- range with no jsonb unnest on the read.

-- +goose Up
-- +goose StatementBegin

-- Dev databases only; nothing is live (pre-launch: no backfills). The UPDATE exists so a
-- developer's database that already holds orders keeps migrating: those rows get their creator,
-- which is NOT the seller the design means (the office often keys a rep's order); no real
-- order is credited this way. Then the column is NOT NULL, and every new order stores the
-- customer lead's assignee.
ALTER TABLE orders.orders ADD COLUMN seller_membership_id uuid;
UPDATE orders.orders SET seller_membership_id = created_by_membership_id WHERE seller_membership_id IS NULL;
ALTER TABLE orders.orders ALTER COLUMN seller_membership_id SET NOT NULL;

-- The "booked" measure: a member's orders placed in a window.
CREATE INDEX idx_orders_orders_tenant_seller_created
    ON orders.orders (tenant_id, seller_membership_id, created_at);

CREATE TABLE orders.sales_ledger (
    tenant_id            uuid        NOT NULL,
    -- the invoice or credit note the row came from
    source_id            uuid        NOT NULL,
    line_no              int         NOT NULL CHECK (line_no >= 0),
    kind                 text        NOT NULL CHECK (kind IN ('invoice', 'credit_note')),
    seller_membership_id uuid        NOT NULL,
    customer_lead_id     uuid        NOT NULL,
    -- NULL on a credit note (a credit note has no product lines)
    product_id           uuid        NULL,
    occurred_at          timestamptz NOT NULL,
    -- pre-tax paise; negative on a credit note
    paise                bigint      NOT NULL,
    quantity             bigint      NOT NULL DEFAULT 0,
    -- the member who issued the invoice or credit note the row came from
    created_by_membership_id uuid    NOT NULL,
    PRIMARY KEY (tenant_id, source_id, line_no)
);

CREATE INDEX idx_orders_sales_ledger_tenant_seller_occurred
    ON orders.sales_ledger (tenant_id, seller_membership_id, occurred_at)
    INCLUDE (paise, quantity, product_id);
-- the whole company's and a lead scope's month reads: what was billed, by whom, of which product,
-- for which customer, all from the index (no heap fetch)
CREATE INDEX idx_orders_sales_ledger_tenant_occurred
    ON orders.sales_ledger (tenant_id, occurred_at)
    INCLUDE (paise, customer_lead_id, product_id, seller_membership_id);

ALTER TABLE orders.sales_ledger ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.sales_ledger FORCE  ROW LEVEL SECURITY;
CREATE POLICY orders_sales_ledger_select ON orders.sales_ledger
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_sales_ledger_insert ON orders.sales_ledger
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.sales_ledger IS
    'What a member billed: one row per invoice line and per credit note (negative), pre-tax. A projection written in the transaction that issues the document; read by the sales-target roll-up and the Home sales numbers.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS orders.sales_ledger;
DROP INDEX IF EXISTS orders.idx_orders_orders_tenant_seller_created;
ALTER TABLE orders.orders DROP COLUMN IF EXISTS seller_membership_id;

-- +goose StatementEnd
