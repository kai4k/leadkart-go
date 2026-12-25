-- +goose Up
-- +goose StatementBegin

CREATE TABLE orders.customer_closures (
    tenant_id        uuid        NOT NULL,
    customer_lead_id uuid        NOT NULL,
    closed_at        timestamptz NULL,
    PRIMARY KEY (tenant_id, customer_lead_id)
);

CREATE TABLE orders.customer_licence_replica (
    tenant_id         uuid        NOT NULL,
    customer_lead_id  uuid        NOT NULL,
    licences          jsonb       NOT NULL,
    event_occurred_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, customer_lead_id)
);

ALTER TABLE orders.customer_closures ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.customer_closures FORCE ROW LEVEL SECURITY;
CREATE POLICY orders_customer_closures_select ON orders.customer_closures
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_customer_closures_insert ON orders.customer_closures
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_customer_closures_update ON orders.customer_closures
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE orders.customer_licence_replica ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.customer_licence_replica FORCE ROW LEVEL SECURITY;
CREATE POLICY orders_customer_licence_replica_select ON orders.customer_licence_replica
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_customer_licence_replica_insert ON orders.customer_licence_replica
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_customer_licence_replica_update ON orders.customer_licence_replica
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.customer_closures IS 'no-author: projection of CRM events';
COMMENT ON TABLE orders.customer_licence_replica IS 'no-author: projection of CRM events';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS orders.customer_licence_replica;
DROP TABLE IF EXISTS orders.customer_closures;
-- +goose StatementEnd
