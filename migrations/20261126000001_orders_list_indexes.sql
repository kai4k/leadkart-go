-- Orders and quotations lists (GET /api/v1/orders/orders, GET /api/v1/orders/quotations).
--
-- The unfiltered, newest-first page of a company (and the placed-date range) walks
-- (tenant_id, created_at DESC, id DESC) with no sort step; nothing served the page with no filter,
-- which would have read and sorted every order of the company. The list statements keep their
-- optional filters as `($n = '' OR state = $n)` terms, which a generic (prepared) plan cannot fold
-- away, so a filtered page is NOT guaranteed to use the (tenant_id, state, ...) or
-- (tenant_id, customer_lead_id, ...) index: the planner may walk this index and filter, which is
-- the pinned and acceptable shape (the plan test runs the shipped statement under a forced generic plan).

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
