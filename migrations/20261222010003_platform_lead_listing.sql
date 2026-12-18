-- Wave 2 marketplace (design 2026-12-17, call 3; ADR 0086 the purchase saga, ADR 0065 multi-buyer): a lead keeps its own sale limit, prices, purchase count and listing
-- state (snapshotted from its tier when staff publish it), so the browse reads one table and a purchase decides on the
-- lead alone, under the lead's row lock. A purchase becomes a saga record (pending, confirmed, failed): a pending or
-- confirmed purchase holds a slot, a failed one releases it and is kept (nothing is deleted).
--
-- Up is safe to run again over any data state (the production checklist's grants repair re-runs migrations): the purchase
-- count is recomputed from the purchases that hold a slot (pending and confirmed), and what carries over is written only
-- where it is not written yet. The Down never deletes a business record (ADR 0071): it refuses while a purchase exists
-- that the old shape cannot hold (pending or failed), as 20261222010001's does for accounts. The data statements run with
-- app.is_platform set, so row level security shows them every company's rows whoever runs the migration.

-- +goose Up
-- +goose StatementBegin

DO $platform$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
END
$platform$;

ALTER TABLE platform.platform_leads
    ADD COLUMN IF NOT EXISTS listing_state        text        NOT NULL DEFAULT 'listed',
    ADD COLUMN IF NOT EXISTS base_price_paisa     bigint      NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS price_override_paisa bigint      NULL,
    ADD COLUMN IF NOT EXISTS purchase_count       int         NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS slots_left           int         GENERATED ALWAYS AS (sale_limit - purchase_count) STORED,
    ADD COLUMN IF NOT EXISTS current_price_paisa  bigint      NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS order_value_rank     smallint    NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS last_verified_at     timestamptz NULL,
    ADD COLUMN IF NOT EXISTS verified_via         text        NOT NULL DEFAULT 'call',
    ADD COLUMN IF NOT EXISTS consent_at           timestamptz NULL,
    ADD COLUMN IF NOT EXISTS consent_asked_by     uuid        NULL,
    ADD COLUMN IF NOT EXISTS public_note          text        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS unlisted_reason      text        NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS phone_key            bytea       NULL,
    ADD COLUMN IF NOT EXISTS search_tokens        text[]      NOT NULL DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS version              bigint      NOT NULL DEFAULT 1;

-- Existing leads take the facts their tier carried (the sale limit was an override or the tier default).
UPDATE platform.platform_leads pl SET
    sale_limit          = COALESCE(pl.sale_limit, t.default_sale_limit),
    base_price_paisa    = t.base_price_paisa,
    current_price_paisa = t.base_price_paisa,
    last_verified_at    = COALESCE(pl.last_verified_at, pl.verified_at)
FROM platform.lead_tiers t
WHERE t.code = pl.tier AND (pl.sale_limit IS NULL OR pl.last_verified_at IS NULL);

ALTER TABLE platform.platform_leads
    ALTER COLUMN sale_limit SET NOT NULL,
    ALTER COLUMN last_verified_at SET NOT NULL,
    DROP CONSTRAINT IF EXISTS platform_leads_listing_check,
    ADD CONSTRAINT platform_leads_listing_check CHECK (
        listing_state IN ('listed','unlisted')
        AND verified_via IN ('call','batch')
        AND purchase_count >= 0 AND purchase_count <= sale_limit
        AND base_price_paisa >= 0 AND current_price_paisa >= 0
        AND (price_override_paisa IS NULL OR price_override_paisa >= 0)
        AND order_value_rank BETWEEN 0 AND 4
    );

-- Browse indexes: every one is partial over the rows a company may buy, so it holds nothing else.
CREATE INDEX IF NOT EXISTS idx_pl_open_verified
    ON platform.platform_leads (last_verified_at DESC, id DESC)
    WHERE listing_state = 'listed' AND purchase_count < sale_limit;
CREATE INDEX IF NOT EXISTS idx_pl_open_price
    ON platform.platform_leads (current_price_paisa, id)
    WHERE listing_state = 'listed' AND purchase_count < sale_limit;
CREATE INDEX IF NOT EXISTS idx_pl_open_slots
    ON platform.platform_leads (slots_left, id)
    WHERE listing_state = 'listed' AND purchase_count < sale_limit;
CREATE INDEX IF NOT EXISTS idx_pl_open_order_value
    ON platform.platform_leads (order_value_rank, last_verified_at, id)
    WHERE listing_state = 'listed' AND purchase_count < sale_limit;
CREATE INDEX IF NOT EXISTS idx_pl_search_tokens_gin ON platform.platform_leads USING gin (search_tokens);
CREATE INDEX IF NOT EXISTS idx_pl_mobile ON platform.platform_leads (mobile_e164);
CREATE INDEX IF NOT EXISTS idx_pl_phone_key ON platform.platform_leads (phone_key) WHERE phone_key IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_pl_source_contact ON platform.platform_leads (source_contact_id);

-- Purchases are saga records.
ALTER TABLE platform.lead_purchases
    ADD COLUMN IF NOT EXISTS state                   text        NOT NULL DEFAULT 'confirmed',
    ADD COLUMN IF NOT EXISTS pricing_mode            text        NULL,
    ADD COLUMN IF NOT EXISTS list_price_paisa        bigint      NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS failure_code            varchar(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS assign_to_membership_id uuid        NULL,
    ADD COLUMN IF NOT EXISTS confirm_in_crm          boolean     NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS crm_lead_id             uuid        NULL,
    ADD COLUMN IF NOT EXISTS crm_linked_existing     boolean     NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS confirmed_at            timestamptz NULL,
    ADD COLUMN IF NOT EXISTS failed_at               timestamptz NULL;

UPDATE platform.lead_purchases SET list_price_paisa = amount_paisa, confirmed_at = purchased_at, pricing_mode = 'paid'
WHERE confirmed_at IS NULL AND state = 'confirmed' AND amount_paisa IS NOT NULL;

ALTER TABLE platform.lead_purchases
    ALTER COLUMN state DROP DEFAULT,
    ALTER COLUMN list_price_paisa DROP DEFAULT,
    ALTER COLUMN amount_paisa DROP NOT NULL,
    DROP CONSTRAINT IF EXISTS lead_purchases_amount_paisa_check,
    DROP CONSTRAINT IF EXISTS lead_purchases_state_check,
    ADD CONSTRAINT lead_purchases_amount_paisa_check CHECK (amount_paisa IS NULL OR amount_paisa >= 0),
    ADD CONSTRAINT lead_purchases_state_check CHECK (
        (state = 'pending'   AND amount_paisa IS NULL     AND confirmed_at IS NULL AND failed_at IS NULL     AND failure_code = '')
        OR (state = 'confirmed' AND amount_paisa IS NOT NULL AND pricing_mode IS NOT NULL AND confirmed_at IS NOT NULL AND failed_at IS NULL AND failure_code = '')
        OR (state = 'failed'    AND amount_paisa IS NULL     AND confirmed_at IS NULL AND failed_at IS NOT NULL AND failure_code <> '')
    );

-- A pending or confirmed purchase holds a slot, a failed one does not: the count is what the purchases say, whatever it was.
UPDATE platform.platform_leads pl SET
    purchase_count = (SELECT count(*) FROM platform.lead_purchases lp WHERE lp.lead_id = pl.id AND lp.state <> 'failed');

-- One live purchase per company and lead: a failed one is kept and does not block a new request.
ALTER TABLE platform.lead_purchases DROP CONSTRAINT IF EXISTS lead_purchases_lead_id_tenant_id_key;
CREATE UNIQUE INDEX IF NOT EXISTS uq_lp_lead_tenant_live
    ON platform.lead_purchases (lead_id, tenant_id) WHERE state <> 'failed';

-- A company sees a lead while it is listed with a slot left, or while it holds a purchase of it that did not fail.
DROP POLICY IF EXISTS pl_select ON platform.platform_leads;
CREATE POLICY pl_select ON platform.platform_leads
    FOR SELECT
    USING (
        app.is_platform()
        OR (listing_state = 'listed' AND purchase_count < sale_limit)
        OR EXISTS (
            SELECT 1 FROM platform.lead_purchases lp
            WHERE lp.lead_id = platform_leads.id
              AND lp.tenant_id = app.current_tenant()
              AND lp.state <> 'failed'
        )
    );


-- The application role never deletes a purchase or a lead: both are business records (ADR 0071).
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT, UPDATE ON platform.platform_leads, platform.lead_purchases TO leadkart_app;
        REVOKE DELETE ON platform.platform_leads, platform.lead_purchases FROM leadkart_app;
    END IF;
END
$$;

DO $platform$
BEGIN
    PERFORM set_config('app.is_platform', '', true);
END
$platform$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- A rollback never destroys business records (ADR 0071): it refuses while a purchase exists that the old shape cannot
-- hold (a pending or failed one). is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM platform.lead_purchases WHERE state <> 'confirmed') THEN
        RAISE EXCEPTION 'migration 20261222010003 down: pending or failed lead purchases exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT DELETE ON platform.platform_leads, platform.lead_purchases TO leadkart_app;
    END IF;
END
$$;

DROP INDEX IF EXISTS platform.uq_lp_lead_tenant_live;
DROP POLICY IF EXISTS pl_select ON platform.platform_leads;
CREATE POLICY pl_select ON platform.platform_leads
    FOR SELECT
    USING (
        app.is_platform()
        OR EXISTS (
            SELECT 1 FROM platform.lead_purchases lp
            WHERE lp.lead_id = platform_leads.id AND lp.tenant_id = app.current_tenant()
        )
        OR (
            SELECT count(*) FROM platform.lead_purchases lp2 WHERE lp2.lead_id = platform_leads.id
        ) < platform_leads.sale_limit
    );
ALTER TABLE platform.lead_purchases
    DROP CONSTRAINT IF EXISTS lead_purchases_state_check,
    DROP CONSTRAINT IF EXISTS lead_purchases_amount_paisa_check;
ALTER TABLE platform.lead_purchases
    ALTER COLUMN amount_paisa SET NOT NULL,
    ADD CONSTRAINT lead_purchases_amount_paisa_check CHECK (amount_paisa >= 0),
    DROP COLUMN IF EXISTS state, DROP COLUMN IF EXISTS pricing_mode, DROP COLUMN IF EXISTS list_price_paisa,
    DROP COLUMN IF EXISTS failure_code, DROP COLUMN IF EXISTS assign_to_membership_id, DROP COLUMN IF EXISTS confirm_in_crm,
    DROP COLUMN IF EXISTS crm_lead_id, DROP COLUMN IF EXISTS crm_linked_existing, DROP COLUMN IF EXISTS confirmed_at,
    DROP COLUMN IF EXISTS failed_at;
ALTER TABLE platform.lead_purchases ADD CONSTRAINT lead_purchases_lead_id_tenant_id_key UNIQUE (lead_id, tenant_id);


DROP INDEX IF EXISTS platform.uq_pl_source_contact;
DROP INDEX IF EXISTS platform.idx_pl_phone_key;
DROP INDEX IF EXISTS platform.idx_pl_mobile;
DROP INDEX IF EXISTS platform.idx_pl_search_tokens_gin;
DROP INDEX IF EXISTS platform.idx_pl_open_order_value;
DROP INDEX IF EXISTS platform.idx_pl_open_slots;
DROP INDEX IF EXISTS platform.idx_pl_open_price;
DROP INDEX IF EXISTS platform.idx_pl_open_verified;
ALTER TABLE platform.platform_leads
    DROP CONSTRAINT IF EXISTS platform_leads_listing_check,
    ALTER COLUMN sale_limit DROP NOT NULL,
    DROP COLUMN IF EXISTS listing_state, DROP COLUMN IF EXISTS base_price_paisa, DROP COLUMN IF EXISTS price_override_paisa,
    DROP COLUMN IF EXISTS slots_left, DROP COLUMN IF EXISTS purchase_count, DROP COLUMN IF EXISTS current_price_paisa, DROP COLUMN IF EXISTS order_value_rank,
    DROP COLUMN IF EXISTS last_verified_at, DROP COLUMN IF EXISTS verified_via, DROP COLUMN IF EXISTS consent_at,
    DROP COLUMN IF EXISTS consent_asked_by, DROP COLUMN IF EXISTS public_note, DROP COLUMN IF EXISTS unlisted_reason,
    DROP COLUMN IF EXISTS phone_key, DROP COLUMN IF EXISTS search_tokens, DROP COLUMN IF EXISTS version;
-- +goose StatementEnd
