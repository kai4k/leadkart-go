-- Marketplace 2.11: a company's lead distribution rules (who a new lead goes to) and the first-call reminder (design call 23).
--   crm.distribution_rules  one row per company: the rules as jsonb (with each rule's rotation position), the cap of open leads per
--                           member, the fallback member and the first-call hours.
--   crm.distribution_picks  one row per lead the rules have decided on (a member, or none: the pool): the replay of the routing step
--                           finds it and does nothing, so a lead is routed once. Append-only.
--   crm.reminders.type      gains 'first_call'.
-- Additive. Pre-launch: nothing to backfill.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE crm.distribution_rules (
    tenant_id                uuid        PRIMARY KEY,
    rules                    jsonb       NOT NULL DEFAULT '[]'::jsonb,
    cap_open_leads           int         NULL CHECK (cap_open_leads IS NULL OR cap_open_leads >= 1),
    fallback_membership_id   uuid        NULL,
    first_call_hours         int         NULL CHECK (first_call_hours IS NULL OR first_call_hours BETWEEN 1 AND 720),
    version                  bigint      NOT NULL,
    updated_at               timestamptz NOT NULL,
    updated_by_membership_id uuid        NOT NULL
);

ALTER TABLE crm.distribution_rules ENABLE ROW LEVEL SECURITY;
ALTER TABLE crm.distribution_rules FORCE  ROW LEVEL SECURITY;

CREATE POLICY distribution_rules_select ON crm.distribution_rules
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY distribution_rules_insert ON crm.distribution_rules
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY distribution_rules_update ON crm.distribution_rules
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE crm.distribution_rules IS
    'A company''s lead distribution rules (marketplace 2.11): one row, written by staff of the company, never deleted. Tenant-scoped FORCE RLS.';

CREATE TABLE crm.distribution_picks (
    tenant_id   uuid        NOT NULL,
    lead_id     uuid        NOT NULL,
    member      uuid        NULL,   -- NULL: no rule took the lead, it stays in the pool
    rule_index  int         NULL,   -- -1 for the fallback member
    picked_at   timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, lead_id),
    CONSTRAINT fk_distribution_picks_lead
        FOREIGN KEY (lead_id, tenant_id) REFERENCES crm.crm_leads (id, tenant_id) ON DELETE RESTRICT
);

ALTER TABLE crm.distribution_picks ENABLE ROW LEVEL SECURITY;
ALTER TABLE crm.distribution_picks FORCE  ROW LEVEL SECURITY;

CREATE POLICY distribution_picks_select ON crm.distribution_picks
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY distribution_picks_insert ON crm.distribution_picks
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
-- Append-only: no UPDATE or DELETE policy (default deny on FORCE RLS).

COMMENT ON TABLE crm.distribution_picks IS
    'What the distribution rules decided for a lead (marketplace 2.11): written once, so a replayed routing step finds it. Append-only. Tenant-scoped FORCE RLS.';

ALTER TABLE crm.reminders DROP CONSTRAINT IF EXISTS reminders_type_check;
ALTER TABLE crm.reminders ADD CONSTRAINT reminders_type_check CHECK (type IN ('callback','mature_lead','manual','first_call'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while a rule set, a pick or a first-call reminder exists.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM crm.distribution_rules) OR EXISTS (SELECT 1 FROM crm.distribution_picks)
       OR EXISTS (SELECT 1 FROM crm.reminders WHERE type = 'first_call') THEN
        RAISE EXCEPTION 'migration 20261229010007 down: distribution rules, picks or first-call reminders exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

ALTER TABLE crm.reminders DROP CONSTRAINT IF EXISTS reminders_type_check;
ALTER TABLE crm.reminders ADD CONSTRAINT reminders_type_check CHECK (type IN ('callback','mature_lead','manual'));
DROP TABLE IF EXISTS crm.distribution_picks;
DROP TABLE IF EXISTS crm.distribution_rules;

-- +goose StatementEnd
