-- A customer lead's state is a GST state code, picked from one shared list (common/gststate.Current),
-- not free text (review GOR-I1). The sales documents take their place of supply from it, and a typed
-- "Maharastra" or "New Delhi" used to fall back silently to the company's own state (CGST + SGST on
-- an inter-state supply). crm.crm_leads.state (text) becomes state_code: two digits, NULL when the
-- lead has no state recorded; a lead without one cannot be quoted (422 customer_state_missing).
--
-- DEVELOPMENT DATABASES ONLY (pre-launch, nothing is live): an existing row keeps a code only when its
-- text names a current state exactly (its GST code, its alpha code or its name, trimmed, letters in
-- any case: the exact part of gststate.Resolve; the resolver's spacing/punctuation folding and former
-- names, which the ingest of a purchased lead uses, are not repeated here); anything else, a
-- misspelling included, becomes NULL. No fuzzy matching. The list below is gststate.Current(); TestMigration_CrmLeadStateCode holds them equal.
-- The column is replaced, not loosened: ADR 0070, addendum of 2026-12-03, G2 (the place of supply is
-- the customer's recorded state, never inferred).

-- +goose Up
-- +goose StatementBegin

ALTER TABLE crm.crm_leads ADD COLUMN state_code varchar(2) NULL
    CONSTRAINT crm_leads_state_code_check CHECK (state_code ~ '^[0-9]{2}$');

UPDATE crm.crm_leads l
SET    state_code = s.code
FROM   (VALUES
    ('01', 'JK', 'Jammu and Kashmir'), ('02', 'HP', 'Himachal Pradesh'), ('03', 'PB', 'Punjab'),
    ('04', 'CH', 'Chandigarh'), ('05', 'UK', 'Uttarakhand'), ('06', 'HR', 'Haryana'), ('07', 'DL', 'Delhi'),
    ('08', 'RJ', 'Rajasthan'), ('09', 'UP', 'Uttar Pradesh'), ('10', 'BR', 'Bihar'), ('11', 'SK', 'Sikkim'),
    ('12', 'AR', 'Arunachal Pradesh'), ('13', 'NL', 'Nagaland'), ('14', 'MN', 'Manipur'), ('15', 'MZ', 'Mizoram'),
    ('16', 'TR', 'Tripura'), ('17', 'ML', 'Meghalaya'), ('18', 'AS', 'Assam'), ('19', 'WB', 'West Bengal'),
    ('20', 'JH', 'Jharkhand'), ('21', 'OR', 'Odisha'), ('22', 'CT', 'Chhattisgarh'), ('23', 'MP', 'Madhya Pradesh'),
    ('24', 'GJ', 'Gujarat'), ('26', 'DN', 'Dadra and Nagar Haveli and Daman and Diu'), ('27', 'MH', 'Maharashtra'),
    ('29', 'KA', 'Karnataka'), ('30', 'GA', 'Goa'), ('31', 'LD', 'Lakshadweep'), ('32', 'KL', 'Kerala'),
    ('33', 'TN', 'Tamil Nadu'), ('34', 'PY', 'Puducherry'), ('35', 'AN', 'Andaman and Nicobar Islands'),
    ('36', 'TG', 'Telangana'), ('37', 'AD', 'Andhra Pradesh'), ('38', 'LA', 'Ladakh'), ('97', 'OT', 'Other Territory')
) AS s(code, alpha, name)
WHERE  btrim(l.state) = s.code
   OR  upper(btrim(l.state)) = s.alpha
   OR  lower(btrim(l.state)) = lower(s.name);

ALTER TABLE crm.crm_leads DROP COLUMN state;

COMMENT ON COLUMN crm.crm_leads.state_code IS
    'The customer''s state as a GST state code (common/gststate.Current); NULL = not recorded. The place of supply of its quotations (GOR-I1).';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE crm.crm_leads ADD COLUMN state text NOT NULL DEFAULT '';
UPDATE crm.crm_leads SET state = state_code WHERE state_code IS NOT NULL;
ALTER TABLE crm.crm_leads DROP COLUMN state_code;

-- +goose StatementEnd
