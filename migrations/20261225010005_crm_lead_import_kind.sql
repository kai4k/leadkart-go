-- LeadKart Go — one source-key space per import kind (CRM lists part B fix wave, review I3; ADR 0084).
--
-- A lead of the Leads sheet and a customer of the Customers sheet may carry the same source key: the legacy
-- system numbers each table from 1. crm.crm_leads takes the import kind that landed a record, and the key is
-- unique per (company, import kind). Every lookup of a key names its kind, so a lead key never reads a
-- customer and a follow-up's lead key binds to a lead only.
--
-- Until now customers were the only imported kind, so a record with an import carries kind 'customers'.
-- That one UPDATE is what lets the CHECK stand; it invents nothing.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE crm.crm_leads ADD COLUMN import_kind varchar(30) NULL;
UPDATE crm.crm_leads SET import_kind = 'customers' WHERE import_id IS NOT NULL;
ALTER TABLE crm.crm_leads
    ADD CONSTRAINT chk_crm_leads_import_kind CHECK ((import_id IS NULL) = (import_kind IS NULL)
                                                    AND (import_kind IS NULL OR import_kind IN ('customers', 'leads')));

DROP INDEX crm.uq_crm_leads_source_key;
CREATE UNIQUE INDEX uq_crm_leads_source_key
    ON crm.crm_leads (tenant_id, import_kind, source_key)
    WHERE source_key IS NOT NULL;

COMMENT ON COLUMN crm.crm_leads.import_kind IS
    'The import kind (customers or leads) that landed the record; NULL for a lead entered by hand or bought. With source_key it is unique per company.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX crm.uq_crm_leads_source_key;
CREATE UNIQUE INDEX uq_crm_leads_source_key
    ON crm.crm_leads (tenant_id, source_key)
    WHERE source_key IS NOT NULL;
ALTER TABLE crm.crm_leads DROP CONSTRAINT chk_crm_leads_import_kind, DROP COLUMN import_kind;
-- +goose StatementEnd
