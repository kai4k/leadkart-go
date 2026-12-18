-- Marketplace 13c: a bought lead whose number the company already holds is attached to the lead that
-- holds it, never made a second lead (design 2.9). The link is the purchase's place in the CRM: the
-- purchase id is the key, so a replayed delivery finds it. A link is written once and never edited or
-- removed (ADR 0071): the table has no UPDATE or DELETE policy; migration 20261229010002 takes the
-- privileges too.
--
-- Additive. Nothing is rewritten; pre-launch, nothing to backfill.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE crm.lead_purchase_links (
    purchase_id      uuid        PRIMARY KEY,
    tenant_id        uuid        NOT NULL,
    lead_id          uuid        NOT NULL,
    platform_lead_id uuid        NOT NULL,
    linked_at        timestamptz NOT NULL,
    CONSTRAINT fk_lead_purchase_links_lead
        FOREIGN KEY (lead_id, tenant_id) REFERENCES crm.crm_leads (id, tenant_id) ON DELETE RESTRICT
);

-- The links of one lead (the purchases it holds).
CREATE INDEX idx_lead_purchase_links_lead
    ON crm.lead_purchase_links (tenant_id, lead_id);

ALTER TABLE crm.lead_purchase_links ENABLE ROW LEVEL SECURITY;
ALTER TABLE crm.lead_purchase_links FORCE  ROW LEVEL SECURITY;

CREATE POLICY lead_purchase_links_select ON crm.lead_purchase_links
    FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());

CREATE POLICY lead_purchase_links_insert ON crm.lead_purchase_links
    FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

-- Append-only: no UPDATE or DELETE policy (default deny on FORCE RLS).

COMMENT ON TABLE crm.lead_purchase_links IS
    'A purchase attached to the lead that already held its number (marketplace 13c). Append-only. Tenant-scoped FORCE RLS.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while a purchase link exists.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM crm.lead_purchase_links) THEN
        RAISE EXCEPTION 'migration 20261229010001 down: lead purchase links exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

DROP TABLE IF EXISTS crm.lead_purchase_links;

-- +goose StatementEnd
