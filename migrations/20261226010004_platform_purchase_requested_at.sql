-- A purchase's stall clock runs from its last request, not from the purchase (ADR 0086 section 5: Try again restarts it).
-- requested_at is when the request was last sent: set with the purchase, moved by a retry. purchased_at stays what My
-- purchases shows. Rows that exist take now() as their last request (a pre-launch table; a pending one is merely not
-- called stalled for one more stall bound).

-- +goose Up
-- +goose StatementBegin
ALTER TABLE platform.lead_purchases ADD COLUMN IF NOT EXISTS requested_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE platform.lead_purchases ALTER COLUMN requested_at DROP DEFAULT;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE platform.lead_purchases DROP COLUMN IF EXISTS requested_at;
-- +goose StatementEnd
