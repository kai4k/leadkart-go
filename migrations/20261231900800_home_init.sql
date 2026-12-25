-- LeadKart Go — the home module: each member's own widget layout per Home kind (PBI-37).
--
-- One row per member and kind, never deleted (ADR 0071): a reset is stored. Tenant RLS with FORCE.
--
-- +goose Up
-- +goose StatementBegin

CREATE SCHEMA IF NOT EXISTS home;

CREATE TABLE home.member_layouts (
    tenant_id     uuid        NOT NULL,
    membership_id uuid        NOT NULL,
    kind          text        NOT NULL CHECK (kind IN ('owner', 'office', 'rep', 'accounts')),
    layout        jsonb       NOT NULL,
    version       bigint      NOT NULL CHECK (version > 0),
    updated_at    timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, membership_id, kind)
);
COMMENT ON TABLE home.member_layouts IS 'no-author: the row is the member''s own, membership_id is its author';

ALTER TABLE home.member_layouts ENABLE ROW LEVEL SECURITY;
ALTER TABLE home.member_layouts FORCE ROW LEVEL SECURITY;
CREATE POLICY member_layouts_select ON home.member_layouts FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY member_layouts_insert ON home.member_layouts FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY member_layouts_update ON home.member_layouts FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP SCHEMA IF EXISTS home CASCADE;
-- +goose StatementEnd
