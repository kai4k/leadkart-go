-- +goose Up
-- The stage check is widened for `merged` (the CRM aggregates of ADR 0060).
-- PBI-26: where a lead came from, a duplicate folded into another lead, and a conversion being undone.
ALTER TABLE crm.crm_leads
    ADD COLUMN channel varchar(20) NOT NULL DEFAULT ''
        CHECK (channel IN ('','walk_in','phone','whatsapp','website','referral','exhibition','field','other')),
    ADD COLUMN campaign text NOT NULL DEFAULT '' CHECK (length(campaign) <= 80),
    ADD COLUMN merged_into_id uuid,
    ADD COLUMN merged_at timestamptz,
    ADD COLUMN converted_from_stage text NOT NULL DEFAULT '',
    ADD COLUMN conversion_undo_requested_at timestamptz,
    ADD COLUMN conversion_undo_failed_reason text NOT NULL DEFAULT '',
    DROP CONSTRAINT crm_leads_stage_check,
    ADD CONSTRAINT crm_leads_stage_check
        CHECK (stage IN ('new','contacted','interested','negotiation','converted','lost','merged'));

CREATE INDEX idx_crm_leads_merged_into ON crm.crm_leads (tenant_id, merged_into_id) WHERE merged_into_id IS NOT NULL;

-- +goose Down
ALTER TABLE crm.crm_leads
    DROP CONSTRAINT crm_leads_stage_check,
    ADD CONSTRAINT crm_leads_stage_check
        CHECK (stage IN ('new','contacted','interested','negotiation','converted','lost')),
    DROP COLUMN channel, DROP COLUMN campaign, DROP COLUMN merged_into_id, DROP COLUMN merged_at,
    DROP COLUMN converted_from_stage, DROP COLUMN conversion_undo_requested_at,
    DROP COLUMN conversion_undo_failed_reason;
