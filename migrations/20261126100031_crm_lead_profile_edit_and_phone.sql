-- G5b LB-3 / LB-4: leads entered and edited by hand.
--
--  * profile_updated_at / profile_updated_by_membership_id: who last edited the contact or profile by
--    hand and when (the attribution stamp); NULL while the lead has never been edited.
--  * idx_crm_leads_tenant_phone: "is this phone already held by a lead of the company" is a point
--    lookup on (tenant, phone) before a hand-entered lead is created or a phone is edited.
--  * uq_crm_leads_tenant_manual_phone: the database's own guard for two hand-entered leads with one
--    phone racing past that lookup. Purchased leads are outside it (the marketplace can sell one
--    number twice; the subscriber must never fail on it).
--
-- Additive; no row is rewritten.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE crm.crm_leads
    ADD COLUMN profile_updated_at              timestamptz NULL,
    ADD COLUMN profile_updated_by_membership_id uuid        NULL;

CREATE INDEX idx_crm_leads_tenant_phone
    ON crm.crm_leads (tenant_id, phone_e164);

CREATE UNIQUE INDEX uq_crm_leads_tenant_manual_phone
    ON crm.crm_leads (tenant_id, phone_e164)
    WHERE source_purchase_id IS NULL;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS crm.uq_crm_leads_tenant_manual_phone;
DROP INDEX IF EXISTS crm.idx_crm_leads_tenant_phone;
ALTER TABLE crm.crm_leads
    DROP COLUMN IF EXISTS profile_updated_by_membership_id,
    DROP COLUMN IF EXISTS profile_updated_at;

-- +goose StatementEnd
