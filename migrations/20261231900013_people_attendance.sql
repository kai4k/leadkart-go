-- LeadKart Go — attendance days: one row per member per business day (PBI-29). No location is stored.
--
-- Nothing here is deleted (ADR 0071). Tenant RLS with FORCE; no DELETE policy.
--
-- +goose Up
-- +goose StatementBegin
CREATE TABLE people.attendance_days (
    id             uuid        PRIMARY KEY,
    tenant_id      uuid        NOT NULL,
    membership_id  uuid        NOT NULL,
    business_date  date        NOT NULL,
    started_at     timestamptz NOT NULL,
    ended_at       timestamptz CHECK (ended_at >= started_at),
    late_minutes   integer     NOT NULL CHECK (late_minutes >= 0),
    worked_minutes integer     NOT NULL CHECK (worked_minutes >= 0),
    start_note     text        NOT NULL CHECK (char_length(start_note) <= 500),
    end_note       text        NOT NULL CHECK (char_length(end_note) <= 500)
);
CREATE UNIQUE INDEX uq_attendance_days_member_date ON people.attendance_days (tenant_id, membership_id, business_date);
COMMENT ON TABLE people.attendance_days IS 'no-author: the member recording their own day is membership_id';

ALTER TABLE people.attendance_days ENABLE ROW LEVEL SECURITY;
ALTER TABLE people.attendance_days FORCE ROW LEVEL SECURITY;
CREATE POLICY attendance_days_select ON people.attendance_days FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY attendance_days_insert ON people.attendance_days FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY attendance_days_update ON people.attendance_days FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM people.attendance_days) THEN
        RAISE EXCEPTION 'people.attendance_days holds records; nothing is ever deleted (ADR 0071)';
    END IF;
END
$$;
DROP TABLE people.attendance_days;
-- +goose StatementEnd
