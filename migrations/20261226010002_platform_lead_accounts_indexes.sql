-- Wave 2 marketplace (design 2026-12-17, call 2): the staff's company list of entitlements sorts three ways, each
-- by its own index (ADR 00NN, list sort and filter: one statement and one index per sort; a nullable key walks the
-- non-null rows, then the null rows by id: one btree on (ends_on, tenant_id) serves both, its nulls last). The list is platform-wide (staff read every company), so the keys carry
-- no tenant prefix.
--
-- company_name_key is the stored, lower-cased, trimmed name in byte order (COLLATE "C"): a prefix search ("starts
-- with acm") is a plain range over it, and the keyset needs a total order a locale cannot change.
--
-- IDEMPOTENT Up: the production checklist's grants repair re-runs migrations.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE platform.lead_accounts
    ADD COLUMN IF NOT EXISTS company_name_key text COLLATE "C" GENERATED ALWAYS AS (lower(btrim(company_name))) STORED;

CREATE INDEX IF NOT EXISTS idx_platform_lead_accounts_company_name
    ON platform.lead_accounts (company_name_key, tenant_id);
CREATE INDEX IF NOT EXISTS idx_platform_lead_accounts_allowance_used
    ON platform.lead_accounts (allowance_used DESC, tenant_id DESC);
CREATE INDEX IF NOT EXISTS idx_platform_lead_accounts_ends_on
    ON platform.lead_accounts (ends_on, tenant_id);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS platform.idx_platform_lead_accounts_ends_on;
DROP INDEX IF EXISTS platform.idx_platform_lead_accounts_allowance_used;
DROP INDEX IF EXISTS platform.idx_platform_lead_accounts_company_name;
ALTER TABLE platform.lead_accounts DROP COLUMN IF EXISTS company_name_key;
-- +goose StatementEnd
