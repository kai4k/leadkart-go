-- AC3b B: when a token receipt's request to its order was last sent. NULL until "Try again" sends it again: the stall clock is
-- then created_at; a retry restarts it at the retry's moment (ADR 0086 section 5).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.receipts ADD COLUMN token_requested_at timestamptz NULL;
ALTER TABLE orders.receipts
    ADD CONSTRAINT chk_orders_receipts_token_requested CHECK (token_requested_at IS NULL OR order_id IS NOT NULL);

COMMENT ON COLUMN orders.receipts.token_requested_at IS
    'When the token request to the order was last sent again (a retry); NULL: the receipt''s created_at.';
-- +goose StatementEnd

-- +goose Down
-- Down drops token_requested_at, which is clock data only (when a token was last asked for), not a business record: nothing is lost that the
-- receipt's own facts do not carry, so it needs no guard.
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.receipts DROP CONSTRAINT chk_orders_receipts_token_requested;
ALTER TABLE orders.receipts DROP COLUMN token_requested_at;
-- +goose StatementEnd
