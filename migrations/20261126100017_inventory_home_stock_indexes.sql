-- Home summary (web contract A-1): the stock alerts read only the batches that matter.
--
-- Expiring and expired stock is "batches that still hold units not set apart, ordered by
-- expiry"; held stock is "batches with units in quarantine". idx_batches_tenant_expiry covers
-- every batch ever received, sold-out ones included, so a walk of it grows with history. These
-- two partial indexes hold only the rows the alerts need (a batch leaves the first when its
-- last unit is sold or set apart), so the Home's reads are bounded by the live stock, not by
-- every batch the company has ever received.
--
-- Additive: two indexes; no row is rewritten.

-- +goose Up
-- +goose StatementBegin

CREATE INDEX idx_batches_tenant_expiry_stocked
    ON inventory.batches (tenant_id, expiry_date, id)
    WHERE quantity_on_hand - quantity_quarantined > 0;

CREATE INDEX idx_batches_tenant_held
    ON inventory.batches (tenant_id, expiry_date, id)
    WHERE quantity_quarantined > 0;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS inventory.idx_batches_tenant_held;
DROP INDEX IF EXISTS inventory.idx_batches_tenant_expiry_stocked;

-- +goose StatementEnd
