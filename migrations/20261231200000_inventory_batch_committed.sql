-- A batch is committed at its first reservation, sale or return to the maker (design W1 purchase and
-- stock): until then its printed details may be corrected, after it they are on a document and are not
-- edited. replaced_by_batch_id and rebatch_in_transit are for the re-batch of a committed batch: the
-- batch that replaced it, and the move not yet finished.
--
-- Pre-launch: no existing row is touched (no backfill).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.batches
    ADD COLUMN committed_at         timestamptz NULL,
    ADD COLUMN replaced_by_batch_id uuid        NULL,
    ADD COLUMN rebatch_in_transit   jsonb       NULL,
    -- Composite on purpose: the replacing batch belongs to the same company.
    ADD CONSTRAINT fk_batches_replaced_by FOREIGN KEY (replaced_by_batch_id, tenant_id)
        REFERENCES inventory.batches (id, tenant_id);

COMMENT ON COLUMN inventory.batches.committed_at IS
    'When the batch was first reserved, sold or returned to its maker; its printed details are corrected only while NULL. Set once.';
COMMENT ON COLUMN inventory.batches.replaced_by_batch_id IS
    'The batch a re-batch replaced this one with. NULL otherwise.';
COMMENT ON COLUMN inventory.batches.rebatch_in_transit IS
    'A re-batch of this batch that has not finished. NULL otherwise.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.batches
    DROP COLUMN rebatch_in_transit,
    DROP COLUMN replaced_by_batch_id,
    DROP COLUMN committed_at;
-- +goose StatementEnd
