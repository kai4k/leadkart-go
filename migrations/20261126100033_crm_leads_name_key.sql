-- G5b LB-10: search a lead by the start of its name, indexed, under row-level security.
--
-- The company's leads are behind RLS, and Postgres evaluates a security qual before any user qual that
-- is not LEAKPROOF; lower(), LIKE and the pg_trgm operators are not (checked: proleakproof is false
-- for lower(text), textlike, texticlike, similarity_op), so neither a trigram index nor an index on
-- lower(contact_name) can serve a name search once RLS applies: the plan degrades to a scan of the
-- whole company's leads. Plain btree comparisons ARE leakproof (text_ge, text_pattern_ge), so the
-- search is a range over a stored, lower-cased copy of the name: contact_name_key >= 'gup' AND
-- contact_name_key < 'guq', served by a (tenant, key) btree under custom and generic plans alike.
-- The key is COLLATE "C" (byte order), so "starts with gup" is exactly the range [gup, guq): under a
-- locale collation the range would also take names that merely sort between the two.
--
-- Additive column (generated, so it can never drift from contact_name) and index; the table is
-- rewritten once, pre-launch.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE crm.crm_leads
    ADD COLUMN contact_name_key text COLLATE "C" GENERATED ALWAYS AS (lower(contact_name)) STORED;

CREATE INDEX idx_crm_leads_tenant_name_key
    ON crm.crm_leads (tenant_id, contact_name_key);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS crm.idx_crm_leads_tenant_name_key;
ALTER TABLE crm.crm_leads DROP COLUMN IF EXISTS contact_name_key;

-- +goose StatementEnd
