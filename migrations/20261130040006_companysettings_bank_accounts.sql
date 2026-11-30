-- Company bank accounts (backlog receivables, design cheque-deposits-design.md): the accounts a deposit
-- slip is paid into. A company keeps its own list; an account is deactivated, never deleted (a slip
-- keeps the label it was paid into). Tenant-scoped, RLS + FORCE. Nothing is live, so no backfill.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE companysettings.bank_accounts (
    id                       uuid        PRIMARY KEY,
    tenant_id                uuid        NOT NULL REFERENCES identity.tenants(id),
    name                     text        NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 100),
    bank                     text        NOT NULL CHECK (length(btrim(bank)) BETWEEN 1 AND 100),
    branch                   text        NOT NULL DEFAULT '' CHECK (length(branch) <= 100),
    ifsc                     text        NOT NULL CHECK (ifsc ~ '^[A-Z]{4}0[A-Z0-9]{6}$'),
    account_number           text        NOT NULL CHECK (account_number ~ '^[0-9]{6,20}$'),
    active                   boolean     NOT NULL DEFAULT true,
    created_at               timestamptz NOT NULL,
    updated_at               timestamptz NOT NULL,
    created_by_membership_id uuid        NOT NULL
);
CREATE INDEX idx_companysettings_bank_accounts_tenant
    ON companysettings.bank_accounts (tenant_id, created_at DESC, id DESC);

ALTER TABLE companysettings.bank_accounts ENABLE ROW LEVEL SECURITY;
ALTER TABLE companysettings.bank_accounts FORCE  ROW LEVEL SECURITY;
CREATE POLICY bank_accounts_select ON companysettings.bank_accounts
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY bank_accounts_insert ON companysettings.bank_accounts
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY bank_accounts_update ON companysettings.bank_accounts
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE companysettings.bank_accounts IS
    'The company''s bank accounts a deposit slip is paid into; deactivated, never deleted.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS companysettings.bank_accounts;

-- +goose StatementEnd
