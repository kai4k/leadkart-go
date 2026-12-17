-- Apply credit 3 (the import's credits applied oldest first): both opening tables are read by import. The preview and
-- the confirm read one import's openings of a company, so each table gets an index on
-- (tenant_id, import_id): the read walks it to the import's openings, then probes each
-- opening's money by key.
--
-- Indexes only: no data moves, the Down loses nothing.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_orders_opening_receivables_import
    ON orders.opening_receivables (tenant_id, import_id);
CREATE INDEX idx_purchase_opening_payables_import
    ON purchase.opening_payables (tenant_id, import_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX purchase.idx_purchase_opening_payables_import;
DROP INDEX orders.idx_orders_opening_receivables_import;
-- +goose StatementEnd
