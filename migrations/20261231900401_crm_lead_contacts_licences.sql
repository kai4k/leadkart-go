-- PBI-26: a lead's secondary contacts and drug licences. Deactivated, never deleted (ADR 0071).
-- +goose Up
CREATE TABLE crm.lead_contacts (
    id          uuid        PRIMARY KEY,
    tenant_id   uuid        NOT NULL,
    lead_id     uuid        NOT NULL,
    name        text        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 100),
    role        text        NOT NULL DEFAULT '' CHECK (char_length(role) <= 60),
    phone_e164  text        NOT NULL DEFAULT '',
    email       text        NOT NULL DEFAULT '',
    active      boolean     NOT NULL DEFAULT true,
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL,
    phone_key   text COLLATE "C" GENERATED ALWAYS AS (right(phone_e164, 10)) STORED,
    CONSTRAINT fk_lead_contacts_lead
        FOREIGN KEY (lead_id, tenant_id) REFERENCES crm.crm_leads (id, tenant_id) ON DELETE RESTRICT
);
ALTER TABLE crm.lead_contacts ENABLE ROW LEVEL SECURITY;
ALTER TABLE crm.lead_contacts FORCE  ROW LEVEL SECURITY;
CREATE POLICY lead_contacts_select ON crm.lead_contacts FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY lead_contacts_insert ON crm.lead_contacts FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY lead_contacts_update ON crm.lead_contacts FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

CREATE TABLE crm.lead_licences (
    tenant_id   uuid        NOT NULL,
    lead_id     uuid        NOT NULL,
    number      text        NOT NULL,
    -- no form and no start date: a number carried over from the imported profile text
    forms       text[]      NOT NULL DEFAULT '{}' CHECK (cardinality(forms) <= 4),
    valid_from  date,
    valid_to    date,
    active      boolean     NOT NULL DEFAULT true,
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, lead_id, number),
    CONSTRAINT fk_lead_licences_lead
        FOREIGN KEY (lead_id, tenant_id) REFERENCES crm.crm_leads (id, tenant_id) ON DELETE RESTRICT
);
ALTER TABLE crm.lead_licences ENABLE ROW LEVEL SECURITY;
ALTER TABLE crm.lead_licences FORCE  ROW LEVEL SECURITY;
CREATE POLICY lead_licences_select ON crm.lead_licences FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY lead_licences_insert ON crm.lead_licences FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY lead_licences_update ON crm.lead_licences FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

CREATE INDEX idx_lead_contacts_lead ON crm.lead_contacts (tenant_id, lead_id);
CREATE INDEX idx_lead_contacts_phone ON crm.lead_contacts (tenant_id, phone_key) WHERE active AND phone_key <> '';

COMMENT ON TABLE crm.lead_contacts IS 'no-author: the HTTP audit trail records who wrote it';
COMMENT ON TABLE crm.lead_licences IS 'no-author: the HTTP audit trail records who wrote it';

-- +goose Down
DROP TABLE crm.lead_licences;
DROP TABLE crm.lead_contacts;
