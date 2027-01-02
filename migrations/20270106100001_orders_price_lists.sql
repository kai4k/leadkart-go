-- Price lists per tier (PTR, PTS) and per party, dated, never deleted (PBI-60). An item taken off a
-- draft list keeps its row at rate 0. IDEMPOTENT Up: the production checklist's grants repair re-runs
-- it (it carries a REVOKE).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

-- The exclusion constraint compares uuid and text for equality beside a date range.
CREATE EXTENSION IF NOT EXISTS btree_gist;

CREATE TABLE IF NOT EXISTS orders.price_lists (
    id                       uuid        NOT NULL,
    tenant_id                uuid        NOT NULL,
    name                     text        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 120),
    tier                     text        NOT NULL CHECK (tier IN ('ptr','pts','party')),
    lead_id                  uuid        NULL,
    valid_from               date        NOT NULL,
    valid_to                 date        NULL CHECK (valid_to >= valid_from),
    status                   text        NOT NULL CHECK (status IN ('draft','active')),
    version                  bigint      NOT NULL CHECK (version > 0),
    created_by_membership_id uuid        NOT NULL,
    created_at               timestamptz NOT NULL,
    updated_by_membership_id uuid        NULL,
    updated_at               timestamptz NULL,
    PRIMARY KEY (tenant_id, id),
    CHECK ((tier = 'party') = (lead_id IS NOT NULL)),
    -- At most one list in use per tier, or per party, on any day.
    CONSTRAINT ex_orders_price_lists_one_in_use EXCLUDE USING gist (
        tenant_id WITH =,
        tier WITH =,
        (COALESCE(lead_id, '00000000-0000-0000-0000-000000000000'::uuid)) WITH =,
        daterange(valid_from, valid_to, '[]') WITH &&
    ) WHERE (status = 'active')
);

CREATE INDEX IF NOT EXISTS idx_orders_price_lists_tenant_created
    ON orders.price_lists (tenant_id, created_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS orders.price_list_items (
    tenant_id     uuid   NOT NULL,
    price_list_id uuid   NOT NULL,
    product_id    uuid   NOT NULL,
    sku           text   NOT NULL,
    product_name  text   NOT NULL,
    rate_paise    bigint NOT NULL CHECK (rate_paise >= 0),
    PRIMARY KEY (tenant_id, price_list_id, product_id),
    FOREIGN KEY (tenant_id, price_list_id) REFERENCES orders.price_lists (tenant_id, id)
);

COMMENT ON TABLE orders.price_list_items IS 'no-author: the price list row carries who changed its items';

ALTER TABLE orders.customer_accounts
    ADD COLUMN IF NOT EXISTS price_tier text NOT NULL DEFAULT 'ptr' CHECK (price_tier IN ('ptr','pts'));
ALTER TABLE orders.customer_account_history
    ADD COLUMN IF NOT EXISTS price_tier text NOT NULL DEFAULT 'ptr' CHECK (price_tier IN ('ptr','pts'));

DROP TRIGGER IF EXISTS row_history ON orders.price_lists;
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.price_lists
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
DROP TRIGGER IF EXISTS row_history ON orders.price_list_items;
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.price_list_items
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,price_list_id,product_id', 'tenant_id', '');

ALTER TABLE orders.price_lists ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.price_lists FORCE ROW LEVEL SECURITY;
ALTER TABLE orders.price_list_items ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.price_list_items FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS orders_price_lists_select ON orders.price_lists;
CREATE POLICY orders_price_lists_select ON orders.price_lists
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
DROP POLICY IF EXISTS orders_price_lists_insert ON orders.price_lists;
CREATE POLICY orders_price_lists_insert ON orders.price_lists
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
DROP POLICY IF EXISTS orders_price_lists_update ON orders.price_lists;
CREATE POLICY orders_price_lists_update ON orders.price_lists
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
DROP POLICY IF EXISTS orders_price_list_items_select ON orders.price_list_items;
CREATE POLICY orders_price_list_items_select ON orders.price_list_items
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
DROP POLICY IF EXISTS orders_price_list_items_insert ON orders.price_list_items;
CREATE POLICY orders_price_list_items_insert ON orders.price_list_items
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
DROP POLICY IF EXISTS orders_price_list_items_update ON orders.price_list_items;
CREATE POLICY orders_price_list_items_update ON orders.price_list_items
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT, UPDATE ON orders.price_lists, orders.price_list_items TO leadkart_app;
        REVOKE DELETE ON orders.price_lists, orders.price_list_items FROM leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE orders.customer_account_history DROP COLUMN IF EXISTS price_tier;
ALTER TABLE orders.customer_accounts DROP COLUMN IF EXISTS price_tier;
DROP TABLE IF EXISTS orders.price_list_items;
DROP TABLE IF EXISTS orders.price_lists;
-- +goose StatementEnd
