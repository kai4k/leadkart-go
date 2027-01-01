-- +goose Up
-- +goose StatementBegin
-- A blocked (recalled) batch: none of its units is reserved, shipped or released until unblocked (PBI-95).
ALTER TABLE inventory.batches
    ADD COLUMN blocked_at   timestamptz,
    ADD COLUMN block_reason text;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE inventory.batches
    DROP COLUMN block_reason, -- ADR 0070
    DROP COLUMN blocked_at;   -- ADR 0070
-- +goose StatementEnd
