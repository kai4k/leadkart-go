-- +goose Up
-- When a lead first reached each open stage, for the CRM funnel report (PBI-35). Written by the trigger alone, on the
-- first move into the stage; leads that moved before this migration keep NULL.
ALTER TABLE crm.crm_leads
    ADD COLUMN contacted_at   timestamptz NULL,
    ADD COLUMN interested_at  timestamptz NULL,
    ADD COLUMN negotiation_at timestamptz NULL;

-- +goose StatementBegin
CREATE FUNCTION crm.stamp_stage_reached() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    CASE NEW.stage
        WHEN 'contacted' THEN NEW.contacted_at := COALESCE(NEW.contacted_at, now());
        WHEN 'interested' THEN NEW.interested_at := COALESCE(NEW.interested_at, now());
        WHEN 'negotiation' THEN NEW.negotiation_at := COALESCE(NEW.negotiation_at, now());
        ELSE NULL;
    END CASE;
    RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER crm_leads_stage_reached BEFORE UPDATE OF stage ON crm.crm_leads
    FOR EACH ROW WHEN (OLD.stage IS DISTINCT FROM NEW.stage) EXECUTE FUNCTION crm.stamp_stage_reached();

-- the lost-reasons report reads a period of lost leads; the call reports read a period of the company's calls
CREATE INDEX idx_crm_leads_tenant_lost_at ON crm.crm_leads (tenant_id, lost_at) WHERE lost_at IS NOT NULL;
CREATE INDEX idx_call_logs_tenant_logged ON crm.call_logs (tenant_id, logged_at DESC, id DESC);

-- +goose Down
DROP INDEX IF EXISTS crm.idx_call_logs_tenant_logged;
DROP INDEX IF EXISTS crm.idx_crm_leads_tenant_lost_at;
DROP TRIGGER IF EXISTS crm_leads_stage_reached ON crm.crm_leads;
DROP FUNCTION IF EXISTS crm.stamp_stage_reached();
ALTER TABLE crm.crm_leads
    DROP COLUMN IF EXISTS negotiation_at,
    DROP COLUMN IF EXISTS interested_at,
    DROP COLUMN IF EXISTS contacted_at;
