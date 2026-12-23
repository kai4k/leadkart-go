-- +goose Up
-- Each module schema is its own database (ADR 0001, ADR 0086): tenant_id stays a plain column, kept
-- consistent by events, and RLS still scopes every row.
ALTER TABLE inventory.products DROP CONSTRAINT IF EXISTS products_tenant_id_fkey;
ALTER TABLE inventory.alert_emissions DROP CONSTRAINT IF EXISTS alert_emissions_tenant_id_fkey;
ALTER TABLE inventory.stock_requests DROP CONSTRAINT IF EXISTS stock_requests_tenant_id_fkey;
ALTER TABLE notifications.notifications DROP CONSTRAINT IF EXISTS notifications_tenant_id_fkey;
ALTER TABLE companysettings.commerce_policy DROP CONSTRAINT IF EXISTS commerce_policy_tenant_id_fkey;
ALTER TABLE companysettings.gst_rates DROP CONSTRAINT IF EXISTS gst_rates_tenant_id_fkey;
ALTER TABLE companysettings.policy_history DROP CONSTRAINT IF EXISTS policy_history_tenant_id_fkey;
ALTER TABLE companysettings.bank_accounts DROP CONSTRAINT IF EXISTS bank_accounts_tenant_id_fkey;

-- +goose Down
ALTER TABLE inventory.products ADD CONSTRAINT products_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES identity.tenants(id);
ALTER TABLE inventory.alert_emissions ADD CONSTRAINT alert_emissions_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES identity.tenants(id);
ALTER TABLE inventory.stock_requests ADD CONSTRAINT stock_requests_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES identity.tenants(id);
ALTER TABLE notifications.notifications ADD CONSTRAINT notifications_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES identity.tenants(id);
ALTER TABLE companysettings.commerce_policy ADD CONSTRAINT commerce_policy_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES identity.tenants(id);
ALTER TABLE companysettings.gst_rates ADD CONSTRAINT gst_rates_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES identity.tenants(id);
ALTER TABLE companysettings.policy_history ADD CONSTRAINT policy_history_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES identity.tenants(id);
ALTER TABLE companysettings.bank_accounts ADD CONSTRAINT bank_accounts_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES identity.tenants(id);
