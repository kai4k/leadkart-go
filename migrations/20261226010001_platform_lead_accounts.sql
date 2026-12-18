-- Wave 2 marketplace (design 2026-12-17, calls 2, 22, 25): the lead account replaces the credit balance.
--
-- platform.lead_accounts: one row per company, its marketplace account: the wallet in paisa and the entitlement
-- LeadKart staff set (pricing mode, free allowance, end date, daily cap). It is one aggregate under one row lock
-- (allowance, daily cap and balance are one money boundary). company_name and company_slug are a projection fed by
-- identity.tenant_registered.v1 and identity.tenant_profile_updated.v1 (no cross-module read); the slug lets staff
-- enter the company's scope. allowance_used counts every purchase the allowance took; used_on / used_today count the
-- purchases of one IST business day for the daily cap.
--
-- platform.lead_account_entries: the account's append-only ledger, one row per purchase_id (the account's final answer: a
-- charge, or a declined entry with the refusal's code, amount 0 and the balance and allowance as they were); the unique key is
-- how a redelivered request is a no-op however the entitlement has changed since. The application role holds SELECT and INSERT only (pg.TablePrivilegeExceptions).
-- The kinds are the three the pilot writes; the gateway adds its own when it exists.
--
-- platform.lead_credits is dropped: no top-up route is left and credits are retired. Pre-launch: no backfill, dev
-- databases are recreated.
--
-- IDEMPOTENT Up: the production checklist's grants repair re-runs it (it carries REVOKEs).

-- +goose Up
-- +goose StatementBegin

CREATE TABLE IF NOT EXISTS platform.lead_accounts (
    tenant_id                    uuid        PRIMARY KEY,
    company_name                 text        NOT NULL CHECK (length(company_name) > 0 AND length(company_name) <= 200),
    company_slug                 varchar(100) NOT NULL CHECK (length(company_slug) > 0),
    balance_paisa                bigint      NOT NULL DEFAULT 0 CHECK (balance_paisa >= 0),
    pricing_mode                 text        NOT NULL DEFAULT 'paid' CHECK (pricing_mode IN ('paid', 'complimentary')),
    allowance_total              integer     CHECK (allowance_total >= 1),
    allowance_used               integer     NOT NULL DEFAULT 0 CHECK (allowance_used >= 0),
    ends_on                      date,
    daily_cap                    integer     CHECK (daily_cap >= 1),
    used_on                      date,
    used_today                   integer     NOT NULL DEFAULT 0 CHECK (used_today >= 0),
    version                      bigint      NOT NULL DEFAULT 1,
    created_at                   timestamptz NOT NULL,
    updated_at                   timestamptz NOT NULL,
    entitlement_set_at           timestamptz,
    entitlement_set_by_person_id uuid,
    -- a paid account carries none of the three limits
    CONSTRAINT lead_accounts_paid_has_no_limits CHECK (
        pricing_mode = 'complimentary' OR (allowance_total IS NULL AND ends_on IS NULL AND daily_cap IS NULL))
);

ALTER TABLE platform.lead_accounts ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform.lead_accounts FORCE  ROW LEVEL SECURITY;

-- a company reads its own account; every write is the platform's (the subscribers, the saga and staff run
-- platform-scoped)
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname = 'platform' AND tablename = 'lead_accounts'
                   AND policyname = 'la_select') THEN
        CREATE POLICY la_select ON platform.lead_accounts
            FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname = 'platform' AND tablename = 'lead_accounts'
                   AND policyname = 'la_insert') THEN
        CREATE POLICY la_insert ON platform.lead_accounts
            FOR INSERT WITH CHECK (app.is_platform());
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname = 'platform' AND tablename = 'lead_accounts'
                   AND policyname = 'la_update') THEN
        CREATE POLICY la_update ON platform.lead_accounts
            FOR UPDATE USING (app.is_platform()) WITH CHECK (app.is_platform());
    END IF;
END
$$;

COMMENT ON TABLE platform.lead_accounts IS
    'A company''s marketplace account: wallet in paisa + the entitlement staff set (design w2-marketplace, call 2). One aggregate under one row lock. Tenant reads own row, writes are platform-scoped. Never deleted.';

CREATE TABLE IF NOT EXISTS platform.lead_account_entries (
    id                   uuid        PRIMARY KEY,
    tenant_id            uuid        NOT NULL,
    kind                 text        NOT NULL CHECK (kind IN ('complimentary_use', 'charge', 'declined')),
    purchase_id          uuid        NOT NULL,
    amount_paisa         bigint      NOT NULL CHECK (amount_paisa >= 0),
    list_price_paisa     bigint      NOT NULL CHECK (list_price_paisa >= 0),
    balance_after_paisa  bigint      NOT NULL CHECK (balance_after_paisa >= 0),
    allowance_used_after integer     NOT NULL CHECK (allowance_used_after >= 0),
    at                   timestamptz NOT NULL,
    code                 varchar(64) NOT NULL DEFAULT '',
    CONSTRAINT lead_account_entries_one_answer_per_purchase UNIQUE (purchase_id),
    CONSTRAINT lead_account_entries_declined_has_code CHECK ((kind = 'declined') = (code <> '')),
    CONSTRAINT lead_account_entries_amount_only_on_a_charge CHECK (kind = 'charge' OR amount_paisa = 0)
);

CREATE INDEX IF NOT EXISTS idx_lae_tenant_at ON platform.lead_account_entries (tenant_id, at DESC, id DESC);

ALTER TABLE platform.lead_account_entries ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform.lead_account_entries FORCE  ROW LEVEL SECURITY;

-- append-only: no UPDATE or DELETE policy
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname = 'platform' AND tablename = 'lead_account_entries'
                   AND policyname = 'lae_select') THEN
        CREATE POLICY lae_select ON platform.lead_account_entries
            FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname = 'platform' AND tablename = 'lead_account_entries'
                   AND policyname = 'lae_insert') THEN
        CREATE POLICY lae_insert ON platform.lead_account_entries
            FOR INSERT WITH CHECK (app.is_platform());
    END IF;
END
$$;

COMMENT ON TABLE platform.lead_account_entries IS
    'The lead account''s append-only ledger, one row per purchase_id: the account''s final answer, so a redelivered request finds its row and is a no-op. SELECT and INSERT only.';

DROP TABLE IF EXISTS platform.lead_credits CASCADE;

-- A purchase under a free allowance records the 0 paisa it cost: the buyer row may now carry 0.
ALTER TABLE platform.lead_purchases DROP CONSTRAINT IF EXISTS lead_purchases_amount_paisa_check;
ALTER TABLE platform.lead_purchases ADD CONSTRAINT lead_purchases_amount_paisa_check CHECK (amount_paisa >= 0);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT, UPDATE ON platform.lead_accounts TO leadkart_app;
        REVOKE DELETE ON platform.lead_accounts FROM leadkart_app;
        GRANT SELECT, INSERT ON platform.lead_account_entries TO leadkart_app;
        REVOKE UPDATE, DELETE ON platform.lead_account_entries FROM leadkart_app;
        GRANT SELECT, INSERT, UPDATE ON platform.platform_leads, platform.lead_purchases TO leadkart_app;
        REVOKE DELETE ON platform.platform_leads, platform.lead_purchases FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while an account or a ledger entry exists.
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM platform.lead_accounts) OR EXISTS (SELECT 1 FROM platform.lead_account_entries) THEN
        RAISE EXCEPTION 'migration 20261226010001 down: lead accounts exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

ALTER TABLE platform.lead_purchases DROP CONSTRAINT IF EXISTS lead_purchases_amount_paisa_check;
ALTER TABLE platform.lead_purchases ADD CONSTRAINT lead_purchases_amount_paisa_check CHECK (amount_paisa > 0) NOT VALID;
DROP TABLE platform.lead_account_entries;
DROP TABLE platform.lead_accounts;

CREATE TABLE platform.lead_credits (
    tenant_id  uuid        PRIMARY KEY,
    balance    bigint      NOT NULL DEFAULT 0 CHECK (balance >= 0),
    version    bigint      NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);
ALTER TABLE platform.lead_credits ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform.lead_credits FORCE  ROW LEVEL SECURITY;
CREATE POLICY lc_select ON platform.lead_credits
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY lc_write ON platform.lead_credits
    FOR ALL USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
-- +goose StatementEnd
