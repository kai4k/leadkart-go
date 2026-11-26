-- G5b C-5: the ledger of a whole product, newest first.
--
-- The per-batch ledger has idx_movements_batch_keyset; a product's ledger spans its batches, and the
-- tenant-wide index (tenant, occurred_at) would walk every movement of the company to find one
-- product's. This index orders one product's movements newest first, so a page is a short walk.
--
-- Additive; no row is rewritten.

-- +goose Up
-- +goose StatementBegin

CREATE INDEX idx_movements_product_keyset
    ON inventory.stock_movements (tenant_id, product_id, occurred_at DESC, id DESC);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS inventory.idx_movements_product_keyset;

-- +goose StatementEnd
