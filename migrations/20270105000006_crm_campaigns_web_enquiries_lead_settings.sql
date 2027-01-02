-- PBI-74: campaigns, the public enquiry form, the mature-lead days, and tags and custom fields on leads.
--   crm.lead_settings   one row per company: the mature days, the public form's key and title, the custom field definitions.
--   crm.crm_leads       gains tags and custom_fields (field id -> value).
--   crm.web_enquiries   one row per public form submission, so a repeat from a known phone is still seen. Append-only.
--   crm.campaigns       a named target list; crm.campaign_leads are its leads (append-only).
-- Additive. Pre-launch: nothing to backfill.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE crm.lead_settings (
    tenant_id                uuid        PRIMARY KEY,
    mature_after_days        int         NOT NULL CHECK (mature_after_days BETWEEN 1 AND 3650),
    web_form_key             text        NULL,
    web_form_title           text        NOT NULL DEFAULT '' CHECK (char_length(web_form_title) <= 100),
    custom_fields            jsonb       NOT NULL DEFAULT '[]'::jsonb,
    version                  bigint      NOT NULL,
    updated_at               timestamptz NOT NULL,
    updated_by_membership_id uuid        NOT NULL,
    CONSTRAINT uq_lead_settings_web_form_key UNIQUE (web_form_key)
);

ALTER TABLE crm.lead_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE crm.lead_settings FORCE  ROW LEVEL SECURITY;

CREATE POLICY lead_settings_select ON crm.lead_settings
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY lead_settings_insert ON crm.lead_settings
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY lead_settings_update ON crm.lead_settings
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE crm.lead_settings IS
    'How a company works its leads: one row, written by staff of the company, never deleted. Tenant-scoped FORCE RLS.';

CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON crm.lead_settings
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id', 'tenant_id', '');

ALTER TABLE crm.crm_leads
    ADD COLUMN tags          text[] NOT NULL DEFAULT '{}',
    ADD COLUMN custom_fields jsonb  NOT NULL DEFAULT '{}'::jsonb;

CREATE TABLE crm.web_enquiries (
    id            uuid        PRIMARY KEY,
    tenant_id     uuid        NOT NULL,
    lead_id       uuid        NOT NULL,
    contact_name  text        NOT NULL CHECK (char_length(contact_name) BETWEEN 1 AND 100),
    phone_e164    text        NOT NULL,
    city          text        NOT NULL CHECK (char_length(city) <= 100),
    pincode       text        NOT NULL,
    message       text        NOT NULL CHECK (char_length(message) <= 1000),
    existing_lead boolean     NOT NULL,
    received_at   timestamptz NOT NULL,
    CONSTRAINT fk_web_enquiries_lead
        FOREIGN KEY (lead_id, tenant_id) REFERENCES crm.crm_leads (id, tenant_id) ON DELETE RESTRICT
);

CREATE INDEX idx_web_enquiries_tenant_received
    ON crm.web_enquiries (tenant_id, received_at DESC, id DESC);

ALTER TABLE crm.web_enquiries ENABLE ROW LEVEL SECURITY;
ALTER TABLE crm.web_enquiries FORCE  ROW LEVEL SECURITY;

CREATE POLICY web_enquiries_select ON crm.web_enquiries
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY web_enquiries_insert ON crm.web_enquiries
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
-- Append-only: no UPDATE or DELETE policy (default deny on FORCE RLS).

COMMENT ON TABLE crm.web_enquiries IS
    'no-author: sent by a stranger through the public form. What was sent through a company''s public enquiry form, with the consent it required. Append-only. Tenant-scoped FORCE RLS.';

CREATE TABLE crm.campaigns (
    id                       uuid        PRIMARY KEY,
    tenant_id                uuid        NOT NULL,
    name                     text        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 100),
    created_by_membership_id uuid        NOT NULL,
    created_at               timestamptz NOT NULL,
    closed_at                timestamptz NULL,
    CONSTRAINT uq_campaigns_id_tenant UNIQUE (id, tenant_id)
);

CREATE INDEX idx_campaigns_tenant_created
    ON crm.campaigns (tenant_id, created_at DESC, id DESC);

ALTER TABLE crm.campaigns ENABLE ROW LEVEL SECURITY;
ALTER TABLE crm.campaigns FORCE  ROW LEVEL SECURITY;

CREATE POLICY campaigns_select ON crm.campaigns
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY campaigns_insert ON crm.campaigns
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY campaigns_update ON crm.campaigns
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE crm.campaigns IS
    'A named target list of leads. Closed, never deleted. Tenant-scoped FORCE RLS.';

CREATE TABLE crm.campaign_leads (
    tenant_id              uuid        NOT NULL,
    campaign_id            uuid        NOT NULL,
    lead_id                uuid        NOT NULL,
    added_by_membership_id uuid        NOT NULL,
    added_at               timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, campaign_id, lead_id),
    CONSTRAINT fk_campaign_leads_campaign
        FOREIGN KEY (campaign_id, tenant_id) REFERENCES crm.campaigns (id, tenant_id) ON DELETE RESTRICT,
    CONSTRAINT fk_campaign_leads_lead
        FOREIGN KEY (lead_id, tenant_id) REFERENCES crm.crm_leads (id, tenant_id) ON DELETE RESTRICT
);

CREATE INDEX idx_campaign_leads_added
    ON crm.campaign_leads (tenant_id, campaign_id, added_at DESC, lead_id DESC);

ALTER TABLE crm.campaign_leads ENABLE ROW LEVEL SECURITY;
ALTER TABLE crm.campaign_leads FORCE  ROW LEVEL SECURITY;

CREATE POLICY campaign_leads_select ON crm.campaign_leads
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY campaign_leads_insert ON crm.campaign_leads
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
-- Append-only: no UPDATE or DELETE policy (default deny on FORCE RLS).

COMMENT ON TABLE crm.campaign_leads IS
    'The leads of a campaign, written once. Tenant-scoped FORCE RLS.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while any of them exist.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM crm.lead_settings) OR EXISTS (SELECT 1 FROM crm.web_enquiries)
       OR EXISTS (SELECT 1 FROM crm.campaigns)
       OR EXISTS (SELECT 1 FROM crm.crm_leads WHERE tags <> '{}' OR custom_fields <> '{}'::jsonb) THEN
        RAISE EXCEPTION 'migration 20270102600000 down: lead settings, web enquiries, campaigns, tags or custom fields exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

DROP TABLE IF EXISTS crm.campaign_leads;
DROP TABLE IF EXISTS crm.campaigns;
DROP TABLE IF EXISTS crm.web_enquiries;
DROP TABLE IF EXISTS crm.lead_settings;
ALTER TABLE crm.crm_leads DROP COLUMN IF EXISTS custom_fields, DROP COLUMN IF EXISTS tags;

-- +goose StatementEnd
