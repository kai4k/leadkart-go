-- ADR 0076 W7 (G4 fix wave, I-7): the Tasks side's per-lead watermark. "Tasks follow the lead" is
-- driven by crm.lead_assigned.v1 events, delivered at least once and possibly out of order (a
-- dead-letter replay). This table remembers, per lead, who holds it now and WHEN that assignment
-- happened; an event older than the watermark is stale and never moves a task backwards.
-- Additive; one row per lead that was ever reassigned.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE tasks.lead_owner (
    tenant_id    uuid        NOT NULL,
    lead_id      uuid        NOT NULL,
    assignee_membership_id uuid NOT NULL,
    assigned_at  timestamptz NOT NULL,
    updated_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, lead_id)
);

ALTER TABLE tasks.lead_owner ENABLE ROW LEVEL SECURITY;
ALTER TABLE tasks.lead_owner FORCE  ROW LEVEL SECURITY;

CREATE POLICY lead_owner_select ON tasks.lead_owner
    FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());

CREATE POLICY lead_owner_insert ON tasks.lead_owner
    FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

CREATE POLICY lead_owner_update ON tasks.lead_owner
    FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE tasks.lead_owner IS
    'ADR 0076 W7. Per-lead watermark of the lead-assigned events the Tasks module has applied: the assignee and the time of the newest one. A stale (older) event is skipped.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS tasks.lead_owner;

-- +goose StatementEnd
