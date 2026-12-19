-- Marketplace wave 2 records (ADR 0090): two columns the design left behind are dropped.
--   platform.lead_purchases.confirm_in_crm   the buyer no longer confirms anything before buying; the CRM attaches a purchase of a
--                                            number the company holds to the lead that holds it (design calls 14-15, amended).
--   platform.platform_leads.phone_key        the keyed stand-in of a lead's number was for the "already in your CRM" hint, which is
--                                            gone; nothing reads it.
-- Pre-launch: nothing to backfill, nothing reads either column.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE platform.lead_purchases DROP COLUMN IF EXISTS confirm_in_crm;
DROP INDEX IF EXISTS platform.idx_pl_phone_key;
ALTER TABLE platform.platform_leads DROP COLUMN IF EXISTS phone_key;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE platform.platform_leads ADD COLUMN IF NOT EXISTS phone_key bytea NULL;
CREATE INDEX IF NOT EXISTS idx_pl_phone_key ON platform.platform_leads (phone_key) WHERE phone_key IS NOT NULL;
ALTER TABLE platform.lead_purchases ADD COLUMN IF NOT EXISTS confirm_in_crm boolean NOT NULL DEFAULT false;

-- +goose StatementEnd
