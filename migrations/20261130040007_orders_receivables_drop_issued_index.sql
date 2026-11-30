-- +goose Up
-- +goose StatementBegin

-- The Home ages what is owed by days past due now, so it reads idx_orders_receivables_tenant_open_due
-- like the receivables list. The by-issue-date index (`> 0`) would let the planner choose between two
-- indexes for the same statement, so it goes.
DROP INDEX IF EXISTS orders.idx_orders_receivables_tenant_open_issued;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

CREATE INDEX idx_orders_receivables_tenant_open_issued
    ON orders.receivables (tenant_id, issued_at, invoice_id)
    WHERE outstanding_paise > 0;

-- +goose StatementEnd
