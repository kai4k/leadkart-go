-- LeadKart Go — a distribution pick is a reservation with an outcome (patch-audit 03): a refused assignment releases it.
--   refused  the members whose assignment of this lead was refused; the rules pass over them when they decide again.
-- The row was append-only; the release and the next pick now update it, so it takes an UPDATE policy.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE crm.distribution_picks ADD COLUMN refused uuid[] NOT NULL DEFAULT '{}';

CREATE POLICY distribution_picks_update ON crm.distribution_picks
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE crm.distribution_picks IS
    'What the distribution rules decided for a lead (marketplace 2.11): one row per lead, so a replayed routing step finds it; a refused assignment releases the pick and the rules decide again. Never deleted. Tenant-scoped FORCE RLS.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';
DROP POLICY distribution_picks_update ON crm.distribution_picks;
ALTER TABLE crm.distribution_picks DROP COLUMN refused;
-- +goose StatementEnd
