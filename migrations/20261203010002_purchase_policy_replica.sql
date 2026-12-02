-- LeadKart Go — purchase.policy_replica (ADR 0070 D6, addendum of 2026-12-03 G4; review GOR-I4).
--
-- Purchase's own event-fed copy of the company commerce policy. Purchase reads the policy's `purchase`
-- group (the goods-receipt and bill tolerances) inside its own document transactions; until now it read
-- Inventory's replica through a bridge, a read of another module's table that Inventory is free to
-- evolve. The shape is the Orders and Inventory replicas':
--
--   * Written only by Purchase's companysettings.policy_changed.v1 / policy_republished.v1 subscriber,
--     which stores a version only when it is NEWER than the stored one, so a duplicate or reordered
--     event changes nothing.
--   * A tenant with NO row reads commercepolicy.Initial (the defaults at version 0); no row is ever
--     stored at version 0.
--   * The daily republish job in companysettings re-announces every stored version, so a company that
--     set its tolerances before this table existed gets them on the next run.
--
-- Tenant-scoped, RLS + FORCE. No author column: the row is a projection of an event, not a human action
-- (the actor is in companysettings.policy_history). The purchase schema's default privileges cover it.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE purchase.policy_replica (
    tenant_id  uuid        PRIMARY KEY,
    version    bigint      NOT NULL CHECK (version >= 1),
    policy     jsonb       NOT NULL CHECK (jsonb_typeof(policy) = 'object'),
    updated_at timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE purchase.policy_replica ENABLE ROW LEVEL SECURITY;
ALTER TABLE purchase.policy_replica FORCE ROW LEVEL SECURITY;

CREATE POLICY purchase_policy_replica_select ON purchase.policy_replica
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY purchase_policy_replica_insert ON purchase.policy_replica
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY purchase_policy_replica_update ON purchase.policy_replica
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE purchase.policy_replica IS
    'Event-fed replica of the company commerce policy (ADR 0070 D6, G4). Upserted only when the event version is newer. No row = defaults at version 0. Tenant-scoped, FORCE RLS.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS purchase.policy_replica CASCADE;

-- +goose StatementEnd
