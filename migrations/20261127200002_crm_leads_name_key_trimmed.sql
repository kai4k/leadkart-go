-- G5 review RG2-M4: the customer-name search key ignores the spaces around a name.
--
-- contact_name_key was lower(contact_name), so a name stored as " Mahesh Agarwal" had the key
-- " mahesh agarwal" and a search for "mah" never found it. The key is now lower(btrim(contact_name)).
-- The search statements compute their bounds from the typed text with the same lower() in SQL
-- (lower($q) and lower($q) || chr(1114111)), so the key and the bounds can no longer be lower-cased by
-- two different functions.
--
-- PostgreSQL 17 ALTER COLUMN ... SET EXPRESSION recomputes the stored column and rebuilds the indexes
-- on it (idx_crm_leads_tenant_name_key, idx_crm_leads_tenant_assignee_name_key) in one rewrite of the
-- table under ACCESS EXCLUSIVE: pre-launch, the table is small.

-- +goose Up
SET LOCAL lock_timeout = '5s';

ALTER TABLE crm.crm_leads
    ALTER COLUMN contact_name_key SET EXPRESSION AS (lower(btrim(contact_name)));

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE crm.crm_leads
    ALTER COLUMN contact_name_key SET EXPRESSION AS (lower(contact_name));
