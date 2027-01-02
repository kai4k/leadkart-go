-- +goose Up
-- PBI-87c: Dispatch can take a recorded delivery back. The order keeps when it last did, so a delivered event
-- that arrives after the correction but happened before it is ignored.
ALTER TABLE orders.orders ADD COLUMN IF NOT EXISTS delivery_corrected_at timestamptz;

-- +goose Down
ALTER TABLE orders.orders DROP COLUMN IF EXISTS delivery_corrected_at;
