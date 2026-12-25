-- The sales register and the GST returns walk a company's notes by issue time.

-- +goose Up
CREATE INDEX idx_orders_credit_notes_tenant_issued ON orders.credit_notes (tenant_id, issued_at, id);

-- +goose Down
DROP INDEX IF EXISTS orders.idx_orders_credit_notes_tenant_issued;
