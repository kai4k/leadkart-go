-- G5b C-7: GET /inventory/products?quarantined=true, the medicines that hold stock back.
--
-- Few batches hold quarantined units at any time, so a partial index over exactly those rows answers
-- "which products hold stock back" without reading the company's batches; the product list's
-- predicate is an EXISTS over that index.
--
-- Additive; no row is rewritten.

-- +goose Up
-- +goose StatementBegin

CREATE INDEX idx_batches_tenant_quarantined
    ON inventory.batches (tenant_id, product_id)
    WHERE quantity_quarantined > 0;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS inventory.idx_batches_tenant_quarantined;

-- +goose StatementEnd
