-- LeadKart Go — the customers a workbook import brings into CRM (workbook importer, owner 2026-12-09;
-- plan Ruling 11).
--
-- A customer is a lead at stage converted. An imported one may have no phone: phone_e164 becomes
-- nullable (NULL only on an imported customer; chk_crm_leads_phone_unless_imported, and the domain,
-- require a phone of every other lead; a lead keeps its phone once it has one). Its CHECK passes on NULL, so a phone that is present
-- keeps the +91 rule.
--
-- One phone per company still holds, but only when a phone is present: uq_crm_leads_tenant_manual_phone
-- is rebuilt with "AND phone_e164 IS NOT NULL" (purchased leads stay outside it, as before).
--
-- The customer-profile columns (Ruling 11): gstin (a GSTIN, 15 characters), address_line1,
-- address_line2, drug_licence_numbers and contact_person (at most 200 characters each). NULL = not
-- recorded. GSTIN and the street used to sit in extra_profile (gst_number, street); pre-launch, no
-- data is moved: those JSON keys are no longer read.
--
-- import_id is the workbook import that created the lead (its source reads 'imported'); NULL
-- otherwise. operator_person_id (ADR 0080, preflight H1): LeadKart staff importing inside operator
-- scope have no membership of the company; an imported lead has exactly one author, a membership or
-- the staff person (chk_crm_leads_import_one_author), and only an import records an operator. An
-- imported lead is never a purchased one.
--
-- idx_crm_leads_tenant_customers_created is the keyset walk of ListCustomerCrmLeadsPage (?missing= and
-- ?source=imported: the converted leads, a slice of a company that buys many prospects), under custom
-- and generic plans alike (the RG2-M14 pattern).
--
-- The Down migration fails, deliberately, while a lead has no phone: a rollback must not invent one.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE crm.crm_leads
    ALTER COLUMN phone_e164 DROP NOT NULL,
    ADD COLUMN gstin                text NULL CONSTRAINT crm_leads_gstin_check CHECK (length(gstin) = 15),
    ADD COLUMN address_line1        text NULL CONSTRAINT crm_leads_address_line1_check CHECK (length(address_line1) <= 200),
    ADD COLUMN address_line2        text NULL CONSTRAINT crm_leads_address_line2_check CHECK (length(address_line2) <= 200),
    ADD COLUMN drug_licence_numbers text NULL CONSTRAINT crm_leads_drug_licence_numbers_check CHECK (length(drug_licence_numbers) <= 200),
    ADD COLUMN contact_person       text NULL CONSTRAINT crm_leads_contact_person_check CHECK (length(contact_person) <= 200),
    ADD COLUMN import_id            uuid NULL,
    ADD COLUMN operator_person_id   uuid NULL,
    ADD CONSTRAINT chk_crm_leads_import_one_author
        CHECK (import_id IS NULL OR num_nonnulls(created_by_membership_id, operator_person_id) = 1),
    ADD CONSTRAINT chk_crm_leads_operator_only_imports CHECK (operator_person_id IS NULL OR import_id IS NOT NULL),
    ADD CONSTRAINT chk_crm_leads_import_not_purchased CHECK (import_id IS NULL OR source_purchase_id IS NULL),
    ADD CONSTRAINT chk_crm_leads_phone_unless_imported CHECK (phone_e164 IS NOT NULL OR import_id IS NOT NULL);

DROP INDEX crm.uq_crm_leads_tenant_manual_phone;
CREATE UNIQUE INDEX uq_crm_leads_tenant_manual_phone
    ON crm.crm_leads (tenant_id, phone_e164)
    WHERE source_purchase_id IS NULL AND phone_e164 IS NOT NULL;

CREATE INDEX idx_crm_leads_tenant_customers_created
    ON crm.crm_leads (tenant_id, created_at DESC, id DESC)
    WHERE stage = 'converted';

COMMENT ON COLUMN crm.crm_leads.phone_e164 IS
    'The lead''s mobile, +91 and 10 digits. NULL only on a customer a workbook import brought without one (it cannot be called until someone adds it).';
COMMENT ON COLUMN crm.crm_leads.import_id IS
    'The workbook import that created the lead (a customer, stage converted, source imported); NULL otherwise.';
COMMENT ON COLUMN crm.crm_leads.operator_person_id IS
    'The LeadKart staff person who imported the lead inside operator scope (ADR 0080); NULL otherwise.';
COMMENT ON COLUMN crm.crm_leads.contact_person IS
    'The person to speak to at the customer; contact_name is the customer''s own name (Ruling 11).';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX crm.idx_crm_leads_tenant_customers_created;
DROP INDEX crm.uq_crm_leads_tenant_manual_phone;
CREATE UNIQUE INDEX uq_crm_leads_tenant_manual_phone
    ON crm.crm_leads (tenant_id, phone_e164)
    WHERE source_purchase_id IS NULL;

COMMENT ON COLUMN crm.crm_leads.phone_e164 IS NULL;
ALTER TABLE crm.crm_leads
    DROP CONSTRAINT chk_crm_leads_phone_unless_imported,
    DROP CONSTRAINT chk_crm_leads_import_not_purchased,
    DROP CONSTRAINT chk_crm_leads_operator_only_imports,
    DROP CONSTRAINT chk_crm_leads_import_one_author,
    DROP COLUMN operator_person_id,
    DROP COLUMN import_id,
    DROP COLUMN contact_person,
    DROP COLUMN drug_licence_numbers,
    DROP COLUMN address_line2,
    DROP COLUMN address_line1,
    DROP COLUMN gstin,
    ALTER COLUMN phone_e164 SET NOT NULL;
-- +goose StatementEnd
