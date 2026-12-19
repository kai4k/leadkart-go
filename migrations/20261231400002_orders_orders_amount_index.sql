-- +goose Up
-- The order list's amount sorts (ADR 0089) walk (tenant_id, grand_total_paise, id). There is no customer-led amount
-- index, as for quotations (20261231400001): one tied with idx_orders_orders_tenant_lead_created for a customer's and a
-- rep's scope's date pages. Their amount sorts read the lead index and sort, bounded by those customers' orders.
CREATE INDEX idx_orders_orders_tenant_amount ON orders.orders (tenant_id, grand_total_paise, id);

-- +goose Down
DROP INDEX orders.idx_orders_orders_tenant_amount;
