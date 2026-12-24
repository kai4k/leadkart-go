-- LeadKart Go — the people module: workday rules and the holiday calendar (PBI-29).
--
-- Nothing here is deleted (ADR 0071): a holiday is deactivated. Tenant RLS with FORCE; no DELETE policy.
--
-- +goose Up
-- +goose StatementBegin

CREATE SCHEMA IF NOT EXISTS people;

CREATE TABLE people.workday_policies (
    tenant_id            uuid        PRIMARY KEY,
    version              bigint      NOT NULL CHECK (version >= 0),
    work_start_minute    integer     NOT NULL CHECK (work_start_minute BETWEEN 0 AND 1439),
    late_grace_minutes   integer     NOT NULL CHECK (late_grace_minutes BETWEEN 0 AND 240),
    half_day_min_minutes integer     NOT NULL CHECK (half_day_min_minutes >= 0),
    full_day_min_minutes integer     NOT NULL CHECK (full_day_min_minutes BETWEEN half_day_min_minutes AND 1440),
    weekly_off_weekdays  smallint[]  NOT NULL,
    saturday_off_weeks   smallint[]  NOT NULL,
    updated_at           timestamptz NOT NULL
);

CREATE TABLE people.holidays (
    id                  uuid        PRIMARY KEY,
    tenant_id           uuid        NOT NULL,
    on_date             date        NOT NULL,
    name                text        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 120),
    kind                text        NOT NULL CHECK (kind IN ('public','optional')),
    active              boolean     NOT NULL,
    deactivation_reason text        NOT NULL CHECK (char_length(deactivation_reason) <= 500)
);
CREATE UNIQUE INDEX uq_holidays_active_date ON people.holidays (tenant_id, on_date) WHERE active;
CREATE INDEX idx_holidays_date ON people.holidays (tenant_id, on_date, id);
COMMENT ON TABLE people.workday_policies IS 'no-author: company setting; the audit log carries who changed it';
COMMENT ON TABLE people.holidays IS 'no-author: company calendar; the audit log carries who changed it';

ALTER TABLE people.workday_policies ENABLE ROW LEVEL SECURITY;
ALTER TABLE people.workday_policies FORCE ROW LEVEL SECURITY;
CREATE POLICY workday_policies_select ON people.workday_policies FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY workday_policies_insert ON people.workday_policies FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY workday_policies_update ON people.workday_policies FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE people.holidays ENABLE ROW LEVEL SECURITY;
ALTER TABLE people.holidays FORCE ROW LEVEL SECURITY;
CREATE POLICY holidays_select ON people.holidays FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY holidays_insert ON people.holidays FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY holidays_update ON people.holidays FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM people.workday_policies) OR EXISTS (SELECT 1 FROM people.holidays) THEN
        RAISE EXCEPTION 'people tables hold records; nothing is ever deleted (ADR 0071)';
    END IF;
END
$$;
DROP SCHEMA people CASCADE;
-- +goose StatementEnd
