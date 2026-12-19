-- +goose Up
-- The Due list's outstanding and issue-date sorts (ADR 0089): each walks its own index over the open documents only,
-- keyset on (value, document_id). The upper bound is the largest bigint, so it is true of every open document; only the two
-- sorted statements state it, so no other read of the open rows can take these indexes and the due:asc walk stays on idx_orders_receivables_tenant_open_due (EXPLAIN-gated).
CREATE INDEX idx_orders_receivables_tenant_outstanding
    ON orders.receivables (tenant_id, outstanding_paise, document_id) WHERE outstanding_paise >= 1 AND outstanding_paise <= 9223372036854775807;
CREATE INDEX idx_orders_receivables_tenant_issued
    ON orders.receivables (tenant_id, issued_at, document_id) WHERE outstanding_paise >= 1 AND outstanding_paise <= 9223372036854775807;

-- +goose Down
DROP INDEX orders.idx_orders_receivables_tenant_issued;
DROP INDEX orders.idx_orders_receivables_tenant_outstanding;
