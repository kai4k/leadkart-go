-- The quotation list sorts and filters by amount (GET /api/v1/orders/quotations?sort=amount:desc), so the current
-- revision's grand total is stored beside the revisions: the repository writes it with every insert and update.
-- Pre-launch: no backfill (the default only lets the column be added, and is dropped again).
--
-- No customer-led amount index: one customer's or a rep's quotations are read by
-- idx_orders_quotations_tenant_lead_created and sorted, bounded by that customer's or that scope's rows. A second
-- (tenant_id, customer_lead_id, ...) index ties with that one on a date-sorted first page of a rep's scope (the same
-- rows either way) and the planner then reads the amount index there (TestListPages_WalkTheirIndexes).

-- +goose Up
-- +goose StatementBegin

ALTER TABLE orders.quotations
    ADD COLUMN grand_total_paise bigint NOT NULL DEFAULT 0 CHECK (grand_total_paise >= 0);
ALTER TABLE orders.quotations ALTER COLUMN grand_total_paise DROP DEFAULT;

CREATE INDEX idx_orders_quotations_tenant_amount
    ON orders.quotations (tenant_id, grand_total_paise, id);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS orders.idx_orders_quotations_tenant_amount;
ALTER TABLE orders.quotations DROP COLUMN grand_total_paise;

-- +goose StatementEnd
