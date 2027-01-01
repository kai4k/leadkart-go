-- A version the web compares to see that a record changed under it (PBI-97). The trigger bumps it,
-- so no writer can forget.

-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION common.bump_version() RETURNS trigger
    LANGUAGE plpgsql
AS $$
BEGIN
    NEW.version := OLD.version + 1;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

ALTER TABLE orders.orders ADD COLUMN version bigint NOT NULL DEFAULT 0;
CREATE TRIGGER trg_orders_bump_version BEFORE UPDATE ON orders.orders
    FOR EACH ROW EXECUTE FUNCTION common.bump_version();

ALTER TABLE orders.approval_requests ADD COLUMN version bigint NOT NULL DEFAULT 0;
CREATE TRIGGER trg_approval_requests_bump_version BEFORE UPDATE ON orders.approval_requests
    FOR EACH ROW EXECUTE FUNCTION common.bump_version();

ALTER TABLE dispatch.consignment_notes ADD COLUMN version bigint NOT NULL DEFAULT 0;
CREATE TRIGGER trg_consignment_notes_bump_version BEFORE UPDATE ON dispatch.consignment_notes
    FOR EACH ROW EXECUTE FUNCTION common.bump_version();

ALTER TABLE inventory.stock_change_requests ADD COLUMN version bigint NOT NULL DEFAULT 0;
CREATE TRIGGER trg_stock_change_requests_bump_version BEFORE UPDATE ON inventory.stock_change_requests
    FOR EACH ROW EXECUTE FUNCTION common.bump_version();

ALTER TABLE inventory.stock_counts ADD COLUMN version bigint NOT NULL DEFAULT 0;
CREATE TRIGGER trg_stock_counts_bump_version BEFORE UPDATE ON inventory.stock_counts
    FOR EACH ROW EXECUTE FUNCTION common.bump_version();

ALTER TABLE platform.lead_purchases ADD COLUMN version bigint NOT NULL DEFAULT 0;
CREATE TRIGGER trg_lead_purchases_bump_version BEFORE UPDATE ON platform.lead_purchases
    FOR EACH ROW EXECUTE FUNCTION common.bump_version();

ALTER TABLE tasks.task_series ADD COLUMN version bigint NOT NULL DEFAULT 0;
CREATE TRIGGER trg_task_series_bump_version BEFORE UPDATE ON tasks.task_series
    FOR EACH ROW EXECUTE FUNCTION common.bump_version();

ALTER TABLE tasks.work_items ADD COLUMN version bigint NOT NULL DEFAULT 0;
CREATE TRIGGER trg_work_items_bump_version BEFORE UPDATE ON tasks.work_items
    FOR EACH ROW EXECUTE FUNCTION common.bump_version();

-- A write that changes only left-out columns still records nothing.
CREATE OR REPLACE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON dispatch.consignment_notes
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', 'pending_repack_packed_at,pending_repack_carrier_name,pending_repack_box_count,pending_repack_weight_grams,pending_repack_expected_delivery_at,pending_repack_by_membership_id,version');
CREATE OR REPLACE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON inventory.stock_change_requests
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', 'version');
CREATE OR REPLACE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON inventory.stock_counts
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', 'version');
CREATE OR REPLACE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.approval_requests
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', 'version');
CREATE OR REPLACE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.orders
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', 'stock_shortfalls,stock_gap,version');
CREATE OR REPLACE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON platform.lead_purchases
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', 'version');

-- +goose Down
DROP TRIGGER trg_orders_bump_version ON orders.orders;
ALTER TABLE orders.orders DROP COLUMN version;
DROP TRIGGER trg_approval_requests_bump_version ON orders.approval_requests;
ALTER TABLE orders.approval_requests DROP COLUMN version;
DROP TRIGGER trg_consignment_notes_bump_version ON dispatch.consignment_notes;
ALTER TABLE dispatch.consignment_notes DROP COLUMN version;
DROP TRIGGER trg_stock_change_requests_bump_version ON inventory.stock_change_requests;
ALTER TABLE inventory.stock_change_requests DROP COLUMN version;
DROP TRIGGER trg_stock_counts_bump_version ON inventory.stock_counts;
ALTER TABLE inventory.stock_counts DROP COLUMN version;
DROP TRIGGER trg_lead_purchases_bump_version ON platform.lead_purchases;
ALTER TABLE platform.lead_purchases DROP COLUMN version;
DROP TRIGGER trg_task_series_bump_version ON tasks.task_series;
ALTER TABLE tasks.task_series DROP COLUMN version;
DROP TRIGGER trg_work_items_bump_version ON tasks.work_items;
ALTER TABLE tasks.work_items DROP COLUMN version;
DROP FUNCTION common.bump_version();
CREATE OR REPLACE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON dispatch.consignment_notes
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', 'pending_repack_packed_at,pending_repack_carrier_name,pending_repack_box_count,pending_repack_weight_grams,pending_repack_expected_delivery_at,pending_repack_by_membership_id');
CREATE OR REPLACE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON inventory.stock_change_requests
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE OR REPLACE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON inventory.stock_counts
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE OR REPLACE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.approval_requests
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE OR REPLACE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.orders
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', 'stock_shortfalls,stock_gap');
CREATE OR REPLACE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON platform.lead_purchases
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
