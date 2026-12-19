-- Sales rules W1: what Inventory answered about a confirmed order's stock.
--   stock_state         none (not asked), awaiting, held (the whole order) or short (nothing held).
--   stock_requested_at  when the stock was last asked for; set exactly while the state is not none.
--   stock_requested_by_membership_id  the member whose action asked; set with stock_requested_at.
--   stock_shortfalls    the short answer's lines: [{product_id, requested_quantity, available_quantity}].
--   stock_gap           the batch a short answer named: {batch_id, batch_number, field}.
-- Pre-launch: nothing to backfill.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE orders.orders
    ADD COLUMN stock_state text NOT NULL DEFAULT 'none' CHECK (stock_state IN ('none', 'awaiting', 'held', 'short')),
    ADD COLUMN stock_requested_at timestamptz NULL,
    ADD COLUMN stock_requested_by_membership_id uuid NULL,
    ADD COLUMN stock_shortfalls jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(stock_shortfalls) = 'array'),
    ADD COLUMN stock_gap jsonb NULL,
    ADD CONSTRAINT orders_orders_stock_requested_check
        CHECK ((stock_state IN ('awaiting', 'held', 'short')) = (stock_requested_at IS NOT NULL)
           AND (stock_requested_at IS NULL) = (stock_requested_by_membership_id IS NULL));

-- The order list's "short" filter reads only the short orders, newest first.
CREATE INDEX idx_orders_orders_tenant_stock_short
    ON orders.orders (tenant_id, created_at DESC, id DESC) WHERE stock_state = 'short';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS orders.idx_orders_orders_tenant_stock_short;
ALTER TABLE orders.orders
    DROP CONSTRAINT IF EXISTS orders_orders_stock_requested_check,
    DROP COLUMN IF EXISTS stock_gap,
    DROP COLUMN IF EXISTS stock_shortfalls,
    DROP COLUMN IF EXISTS stock_requested_by_membership_id,
    DROP COLUMN IF EXISTS stock_requested_at,
    DROP COLUMN IF EXISTS stock_state;

-- +goose StatementEnd
