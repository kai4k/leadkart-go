-- "Already in your CRM" (marketplace 2.9, Task 12b): which numbers a company's CRM holds, as a projection the platform keeps of the
-- CRM's own events (crm.leads_registered.v1 and crm.lead_phone_changed.v1). One row per CRM lead of a company, keyed by the same
-- keyed stand-in the marketplace leads carry (platform_leads.phone_key, HMAC-SHA-256 of the E.164 number under the server secret),
-- so neither module stores the other's plain number in a shared index. The row is replaced when the lead's number changes
-- (occurred_at keeps an older event from replacing a newer one) and holds no key while the lead has no number.
-- Tenant reads its own rows; writes are platform-scoped (the projection subscribers). Never deleted: a CRM lead is never deleted.
-- +goose Up
-- +goose StatementBegin

CREATE TABLE IF NOT EXISTS platform.tenant_lead_phones (
    tenant_id    uuid        NOT NULL,
    lead_id      uuid        NOT NULL,
    phone_key    bytea,
    occurred_at  timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, lead_id)
);

-- "Does this company hold this number": one probe by (tenant, key).
CREATE INDEX IF NOT EXISTS idx_tlp_tenant_phone ON platform.tenant_lead_phones (tenant_id, phone_key) WHERE phone_key IS NOT NULL;

ALTER TABLE platform.tenant_lead_phones ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform.tenant_lead_phones FORCE  ROW LEVEL SECURITY;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname = 'platform' AND tablename = 'tenant_lead_phones'
                   AND policyname = 'tlp_select') THEN
        CREATE POLICY tlp_select ON platform.tenant_lead_phones
            FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname = 'platform' AND tablename = 'tenant_lead_phones'
                   AND policyname = 'tlp_insert') THEN
        CREATE POLICY tlp_insert ON platform.tenant_lead_phones
            FOR INSERT WITH CHECK (app.is_platform());
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname = 'platform' AND tablename = 'tenant_lead_phones'
                   AND policyname = 'tlp_update') THEN
        CREATE POLICY tlp_update ON platform.tenant_lead_phones
            FOR UPDATE USING (app.is_platform()) WITH CHECK (app.is_platform());
    END IF;
END
$$;

COMMENT ON TABLE platform.tenant_lead_phones IS
    'Projection of the CRM''s events: the keyed stand-in of the number each CRM lead of a company holds, so the marketplace can say "already in your CRM". Never deleted.';

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT, UPDATE ON platform.tenant_lead_phones TO leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A projection of events that stay in the outbox: dropping it loses nothing a replay cannot rebuild.
DROP TABLE IF EXISTS platform.tenant_lead_phones;
-- +goose StatementEnd
