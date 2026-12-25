-- LeadKart Go — the analytics module: rep activity facts and activity targets (PBI-32).
--
-- facts is an event-fed projection, insert-only: the primary key is the source record's identity,
-- so a replayed event hits its own row and the totals cannot change. Metrics are folded at read.
-- Nothing is deleted (ADR 0071). Tenant RLS with FORCE; no DELETE policy, and none to update a fact.
--
-- +goose Up
-- +goose StatementBegin

CREATE SCHEMA IF NOT EXISTS analytics;

CREATE TABLE analytics.facts (
    tenant_id   uuid        NOT NULL,
    kind        text        NOT NULL,
    key         text        NOT NULL,
    at          timestamptz NOT NULL,
    member_id   uuid,
    ref_id      uuid,
    party_id    uuid,
    amount      bigint      NOT NULL,
    detail      text        NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, kind, key)
);
CREATE INDEX idx_facts_at ON analytics.facts (tenant_id, at);
CREATE INDEX idx_facts_ref ON analytics.facts (tenant_id, ref_id);
CREATE INDEX idx_facts_party ON analytics.facts (tenant_id, party_id);

CREATE TABLE analytics.activity_targets (
    tenant_id                uuid        NOT NULL,
    membership_id            uuid        NOT NULL,
    period                   text        NOT NULL CHECK (period ~ '^\d{4}-(0[1-9]|1[0-2])$'),
    targets                  jsonb       NOT NULL,
    version                  integer     NOT NULL CHECK (version > 0),
    created_by_membership_id uuid,
    updated_by_membership_id uuid,
    updated_at               timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, membership_id, period)
);
CREATE INDEX idx_activity_targets_period ON analytics.activity_targets (tenant_id, period);
COMMENT ON TABLE analytics.facts IS 'no-author: event-fed projection (w4 design §6), no human author';

ALTER TABLE analytics.facts ENABLE ROW LEVEL SECURITY;
ALTER TABLE analytics.facts FORCE ROW LEVEL SECURITY;
CREATE POLICY facts_select ON analytics.facts FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY facts_insert ON analytics.facts FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE analytics.activity_targets ENABLE ROW LEVEL SECURITY;
ALTER TABLE analytics.activity_targets FORCE ROW LEVEL SECURITY;
CREATE POLICY activity_targets_select ON analytics.activity_targets FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY activity_targets_insert ON analytics.activity_targets FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY activity_targets_update ON analytics.activity_targets FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM analytics.facts) OR EXISTS (SELECT 1 FROM analytics.activity_targets) THEN
        RAISE EXCEPTION 'analytics tables hold records; nothing is ever deleted (ADR 0071)';
    END IF;
END
$$;
DROP SCHEMA analytics CASCADE;
-- +goose StatementEnd
