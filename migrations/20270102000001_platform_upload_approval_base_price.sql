-- +goose Up
-- An approval fixes the tier's base price (and stores the effective sale limit) so a later tier change cannot reprice its contacts.
-- Approvals given before this have none: the tier they were given under is not known.
ALTER TABLE platform.contact_uploads ADD COLUMN IF NOT EXISTS approval_base_price_paisa bigint CHECK (approval_base_price_paisa >= 0);

-- +goose Down
ALTER TABLE platform.contact_uploads DROP COLUMN IF EXISTS approval_base_price_paisa;
