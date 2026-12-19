-- Checkout counts a company's pending purchases on every call. Pending is a passing state, so the
-- partial index holds only those rows. Additive; no row is rewritten.

-- +goose Up
-- +goose StatementBegin

CREATE INDEX idx_lp_tenant_pending
    ON platform.lead_purchases (tenant_id)
    WHERE state = 'pending';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS platform.idx_lp_tenant_pending;

-- +goose StatementEnd
