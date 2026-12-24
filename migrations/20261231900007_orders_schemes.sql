-- x+y free quantity schemes (PBI-25). A scheme's customer list is versioned and append-only: an edit
-- writes a new version, never deletes. IDEMPOTENT Up: the production checklist's grants repair re-runs
-- it (it carries a REVOKE).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS orders.schemes (
    id                       uuid        NOT NULL,
    tenant_id                uuid        NOT NULL,
    name                     text        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 120),
    product_id               uuid        NOT NULL,
    sku                      text        NOT NULL,
    product_name             text        NOT NULL,
    buy_quantity             integer     NOT NULL CHECK (buy_quantity BETWEEN 1 AND 10000),
    free_quantity            integer     NOT NULL CHECK (free_quantity BETWEEN 1 AND 10000),
    applies_to               text        NOT NULL CHECK (applies_to IN ('all','customers')),
    valid_from               date        NOT NULL,
    valid_to                 date        NULL CHECK (valid_to >= valid_from),
    status                   text        NOT NULL CHECK (status IN ('active','inactive')),
    version                  bigint      NOT NULL CHECK (version > 0),
    customers_version        integer     NOT NULL DEFAULT 1,
    created_by_membership_id uuid        NOT NULL,
    created_at               timestamptz NOT NULL,
    updated_by_membership_id uuid        NULL,
    updated_at               timestamptz NULL,
    PRIMARY KEY (tenant_id, id)
);

CREATE INDEX IF NOT EXISTS idx_orders_schemes_tenant_created ON orders.schemes (tenant_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_orders_schemes_tenant_product ON orders.schemes (tenant_id, product_id, status, valid_from);
CREATE INDEX IF NOT EXISTS idx_orders_schemes_tenant_name_lower ON orders.schemes (tenant_id, lower(name) text_pattern_ops);

CREATE TABLE IF NOT EXISTS orders.scheme_customers (
    tenant_id         uuid    NOT NULL,
    scheme_id         uuid    NOT NULL,
    customers_version integer NOT NULL,
    customer_lead_id  uuid    NOT NULL,
    PRIMARY KEY (tenant_id, scheme_id, customers_version, customer_lead_id),
    FOREIGN KEY (tenant_id, scheme_id) REFERENCES orders.schemes (tenant_id, id)
);

CREATE INDEX IF NOT EXISTS idx_orders_scheme_customers_lead
    ON orders.scheme_customers (tenant_id, customer_lead_id, scheme_id, customers_version);

COMMENT ON TABLE orders.scheme_customers IS 'no-author: the scheme row carries who changed the list';

ALTER TABLE orders.schemes ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.schemes FORCE ROW LEVEL SECURITY;
ALTER TABLE orders.scheme_customers ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.scheme_customers FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS orders_schemes_select ON orders.schemes;
CREATE POLICY orders_schemes_select ON orders.schemes
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
DROP POLICY IF EXISTS orders_schemes_insert ON orders.schemes;
CREATE POLICY orders_schemes_insert ON orders.schemes
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
DROP POLICY IF EXISTS orders_schemes_update ON orders.schemes;
CREATE POLICY orders_schemes_update ON orders.schemes
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
DROP POLICY IF EXISTS orders_scheme_customers_select ON orders.scheme_customers;
CREATE POLICY orders_scheme_customers_select ON orders.scheme_customers
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
DROP POLICY IF EXISTS orders_scheme_customers_insert ON orders.scheme_customers;
CREATE POLICY orders_scheme_customers_insert ON orders.scheme_customers
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT, UPDATE ON orders.schemes TO leadkart_app;
        REVOKE DELETE ON orders.schemes FROM leadkart_app;
        GRANT SELECT, INSERT ON orders.scheme_customers TO leadkart_app;
        REVOKE UPDATE, DELETE ON orders.scheme_customers FROM leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS orders.scheme_customers;
DROP TABLE IF EXISTS orders.schemes;
-- +goose StatementEnd
