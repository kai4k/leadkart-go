-- Orders and quotations lists (GET /api/v1/orders/orders, GET /api/v1/orders/quotations).
--
-- The unfiltered, newest-first page of a company (and the placed-date range) walks
-- (tenant_id, created_at DESC, id DESC) with no sort step. The existing (tenant_id, state, ...) and
-- (tenant_id, customer_lead_id, ...) indexes serve the filtered pages; nothing served the page with
-- no filter, which would have read and sorted every order of the company.

-- +goose Up
-- +goose StatementBegin

CREATE INDEX idx_orders_orders_tenant_created
    ON orders.orders (tenant_id, created_at DESC, id DESC);
CREATE INDEX idx_orders_quotations_tenant_created
    ON orders.quotations (tenant_id, created_at DESC, id DESC);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS orders.idx_orders_quotations_tenant_created;
DROP INDEX IF EXISTS orders.idx_orders_orders_tenant_created;

-- +goose StatementEnd
