-- +goose Up
-- +goose StatementBegin
-- PBI-19: each company's customers' phones, projected from crm.customer_phones_set.v1; the marketplace does not offer a
-- company the listing of its own customer's number. One row per CRM lead, so a corrected phone replaces the old one.
-- The company reads only its own rows; only the platform plane (the subscriber) writes.
-- Pre-launch: nothing is live, so nothing is backfilled.
CREATE TABLE IF NOT EXISTS platform.tenant_customer_phones (
    tenant_id   uuid        NOT NULL,
    crm_lead_id uuid        NOT NULL,
    mobile_e164 text        NOT NULL CHECK (mobile_e164 <> ''),
    occurred_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, crm_lead_id)
);
CREATE INDEX IF NOT EXISTS idx_tenant_customer_phones_mobile ON platform.tenant_customer_phones (tenant_id, mobile_e164);

ALTER TABLE platform.tenant_customer_phones ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform.tenant_customer_phones FORCE ROW LEVEL SECURITY;

DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname = 'platform' AND tablename = 'tenant_customer_phones' AND policyname = 'tenant_customer_phones_access') THEN
        CREATE POLICY tenant_customer_phones_access ON platform.tenant_customer_phones
            USING (app.is_platform() OR tenant_id = app.current_tenant())
            WITH CHECK (app.is_platform());
    END IF;
END $$;

DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT, UPDATE ON platform.tenant_customer_phones TO leadkart_app;
        REVOKE DELETE ON platform.tenant_customer_phones FROM leadkart_app;
    END IF;
END $$;

COMMENT ON TABLE platform.tenant_customer_phones IS 'no-author: event-fed read model (PBI-19), phones of each company''s customers, hidden from that company in the marketplace.';
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS platform.tenant_customer_phones;
