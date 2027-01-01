-- Change history (PBI-89). Every insert, update and delete on a financial record or master adds one row to
-- common.row_history in the same transaction, whoever runs the statement. Which tables and columns are
-- recorded is listed in internal/common/pg/testdata/row_history_tables.txt.

-- +goose Up
CREATE TABLE common.row_history (
    id              bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    table_name      text        NOT NULL,
    row_key         jsonb       NOT NULL,
    tenant_id       uuid,
    actor_id        text        NOT NULL,
    act_operator_id text,
    correlation_id  text,
    db_role         text        NOT NULL,
    changed_at      timestamptz NOT NULL DEFAULT clock_timestamp(),
    operation       text        NOT NULL CHECK (operation IN ('INSERT', 'UPDATE', 'DELETE')),
    old_values      jsonb,
    new_values      jsonb
);
COMMENT ON TABLE common.row_history IS 'no-author: written only by the row_history triggers, which name the actor';

ALTER TABLE common.row_history ENABLE ROW LEVEL SECURITY;
ALTER TABLE common.row_history FORCE ROW LEVEL SECURITY;
CREATE POLICY row_history_insert ON common.row_history FOR INSERT WITH CHECK (true);
CREATE POLICY row_history_select ON common.row_history FOR SELECT USING (app.is_platform());

-- TG_ARGV: primary key columns, the tenant column ('' for a platform table), the columns left out.
-- Generated columns are always left out. An update that changes no kept column writes nothing.
-- +goose StatementBegin
CREATE FUNCTION common.record_row_history() RETURNS trigger
    LANGUAGE plpgsql
    SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
AS $$
DECLARE
    skipped text[] := string_to_array(TG_ARGV[2], ',') || ARRAY(
        SELECT attname::text FROM pg_attribute
         WHERE attrelid = TG_RELID AND attgenerated <> '' AND NOT attisdropped);
    old_row jsonb;
    new_row jsonb;
    row_now jsonb;
BEGIN
    IF TG_OP <> 'INSERT' THEN
        old_row := to_jsonb(OLD);
    END IF;
    IF TG_OP <> 'DELETE' THEN
        new_row := to_jsonb(NEW);
    END IF;
    row_now := coalesce(new_row, old_row);
    old_row := old_row - skipped;
    new_row := new_row - skipped;

    IF TG_OP = 'UPDATE' THEN
        SELECT jsonb_object_agg(key, old_row -> key), jsonb_object_agg(key, value)
          INTO old_row, new_row
          FROM jsonb_each(new_row)
         WHERE value IS DISTINCT FROM old_row -> key;
        IF new_row IS NULL THEN
            RETURN NULL;
        END IF;
    END IF;

    INSERT INTO common.row_history
        (table_name, row_key, tenant_id, actor_id, act_operator_id, correlation_id, db_role,
         operation, old_values, new_values)
    VALUES (
        TG_TABLE_SCHEMA || '.' || TG_TABLE_NAME,
        (SELECT jsonb_object_agg(k, row_now -> k) FROM unnest(string_to_array(TG_ARGV[0], ',')) AS k),
        (row_now ->> nullif(TG_ARGV[1], ''))::uuid,
        coalesce(nullif(current_setting('app.actor_id', true), ''), 'system'),
        nullif(current_setting('app.act_operator_id', true), ''),
        nullif(current_setting('app.correlation_id', true), ''),
        session_user,
        TG_OP, old_row, new_row);
    RETURN NULL;
END
$$;
-- +goose StatementEnd
-- A role that may run the function could attach it to its own table and write history that never happened.
REVOKE EXECUTE ON FUNCTION common.record_row_history() FROM PUBLIC;

CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON companysettings.bank_accounts
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON companysettings.commerce_policy
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON companysettings.document_settings
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON companysettings.gst_rates
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON crm.crm_leads
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', 'pending_owner_mobile,pending_owner_email,last_contacted_at,next_follow_up_at,pending_note,pending_follow_up_at');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON crm.lead_contacts
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON crm.lead_licences
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,lead_id,number', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON dispatch.consignment_notes
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', 'pending_repack_packed_at,pending_repack_carrier_name,pending_repack_box_count,pending_repack_weight_grams,pending_repack_expected_delivery_at,pending_repack_by_membership_id');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON dispatch.order_cancellations
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,order_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON dispatch.order_reopens
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,order_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON identity.company_drug_licences
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON identity.membership_permission_overrides
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('membership_id,permission_name', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON identity.permission_requests
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON identity.persons
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', '', 'current_sessions');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON identity.role_assignments
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('membership_id,role_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON identity.role_hierarchy_edges
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON identity.roles
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON identity.tenant_memberships
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON identity.tenants
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON inventory.batches
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', 'pending_maker_key,rebatch_in_transit');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON inventory.products
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', 'pending_maker_key');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON inventory.stock_change_requests
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON inventory.stock_count_lines
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('count_id,batch_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON inventory.stock_counts
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON inventory.stock_movements
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.advance_refunds
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.approval_requests
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.cheque_allocations
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,cheque_id,order_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.cheque_returns
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.cheques
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.credit_applications
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.credit_notes
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.customer_accounts
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,customer_lead_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.deposit_slip_cheques
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,slip_id,cheque_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.deposit_slips
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.invoices
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.opening_receivables
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.order_batch_allocations
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,reservation_request_id,batch_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.order_cancel_settlements
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,order_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.order_token_answers
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,receipt_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.orders
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', 'stock_shortfalls,stock_gap');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.payments
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.quotations
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.receipt_effect_dismissals
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,receipt_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.receipt_order_effects
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,receipt_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.receipts
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.scheme_customers
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,scheme_id,customers_version,customer_lead_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.schemes
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON orders.write_offs
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON platform.contact_uploads
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', '', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON platform.lead_account_entries
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON platform.lead_accounts
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON platform.lead_discount_rule
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('only_row', '', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON platform.lead_purchases
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON platform.lead_tiers
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('code', '', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON platform.platform_leads
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', '', 'search_tokens,masked_name,masked_pincode');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON purchase.bill_receipts
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,goods_receipt_id,bill_id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON purchase.bills
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON purchase.credit_applications
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('tenant_id,id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON purchase.debit_notes
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON purchase.goods_receipts
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON purchase.jobwork_challans
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON purchase.material_movements
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON purchase.materials
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON purchase.opening_payables
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON purchase.purchase_orders
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON purchase.supplier_payments
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON purchase.suppliers
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('id', 'tenant_id', '');
CREATE TRIGGER row_history AFTER INSERT OR UPDATE OR DELETE ON shared.product_category_gst_defaults
    FOR EACH ROW EXECUTE FUNCTION common.record_row_history('category', '', '');

-- +goose Down
-- A rollback never destroys business records (ADR 0071).
-- +goose StatementBegin
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM common.row_history) THEN
        RAISE EXCEPTION 'migration 20270101173748 down: change history exists (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
-- +goose StatementEnd
DROP TRIGGER row_history ON companysettings.bank_accounts;
DROP TRIGGER row_history ON companysettings.commerce_policy;
DROP TRIGGER row_history ON companysettings.document_settings;
DROP TRIGGER row_history ON companysettings.gst_rates;
DROP TRIGGER row_history ON crm.crm_leads;
DROP TRIGGER row_history ON crm.lead_contacts;
DROP TRIGGER row_history ON crm.lead_licences;
DROP TRIGGER row_history ON dispatch.consignment_notes;
DROP TRIGGER row_history ON dispatch.order_cancellations;
DROP TRIGGER row_history ON dispatch.order_reopens;
DROP TRIGGER row_history ON identity.company_drug_licences;
DROP TRIGGER row_history ON identity.membership_permission_overrides;
DROP TRIGGER row_history ON identity.permission_requests;
DROP TRIGGER row_history ON identity.persons;
DROP TRIGGER row_history ON identity.role_assignments;
DROP TRIGGER row_history ON identity.role_hierarchy_edges;
DROP TRIGGER row_history ON identity.roles;
DROP TRIGGER row_history ON identity.tenant_memberships;
DROP TRIGGER row_history ON identity.tenants;
DROP TRIGGER row_history ON inventory.batches;
DROP TRIGGER row_history ON inventory.products;
DROP TRIGGER row_history ON inventory.stock_change_requests;
DROP TRIGGER row_history ON inventory.stock_count_lines;
DROP TRIGGER row_history ON inventory.stock_counts;
DROP TRIGGER row_history ON inventory.stock_movements;
DROP TRIGGER row_history ON orders.advance_refunds;
DROP TRIGGER row_history ON orders.approval_requests;
DROP TRIGGER row_history ON orders.cheque_allocations;
DROP TRIGGER row_history ON orders.cheque_returns;
DROP TRIGGER row_history ON orders.cheques;
DROP TRIGGER row_history ON orders.credit_applications;
DROP TRIGGER row_history ON orders.credit_notes;
DROP TRIGGER row_history ON orders.customer_accounts;
DROP TRIGGER row_history ON orders.deposit_slip_cheques;
DROP TRIGGER row_history ON orders.deposit_slips;
DROP TRIGGER row_history ON orders.invoices;
DROP TRIGGER row_history ON orders.opening_receivables;
DROP TRIGGER row_history ON orders.order_batch_allocations;
DROP TRIGGER row_history ON orders.order_cancel_settlements;
DROP TRIGGER row_history ON orders.order_token_answers;
DROP TRIGGER row_history ON orders.orders;
DROP TRIGGER row_history ON orders.payments;
DROP TRIGGER row_history ON orders.quotations;
DROP TRIGGER row_history ON orders.receipt_effect_dismissals;
DROP TRIGGER row_history ON orders.receipt_order_effects;
DROP TRIGGER row_history ON orders.receipts;
DROP TRIGGER row_history ON orders.scheme_customers;
DROP TRIGGER row_history ON orders.schemes;
DROP TRIGGER row_history ON orders.write_offs;
DROP TRIGGER row_history ON platform.contact_uploads;
DROP TRIGGER row_history ON platform.lead_account_entries;
DROP TRIGGER row_history ON platform.lead_accounts;
DROP TRIGGER row_history ON platform.lead_discount_rule;
DROP TRIGGER row_history ON platform.lead_purchases;
DROP TRIGGER row_history ON platform.lead_tiers;
DROP TRIGGER row_history ON platform.platform_leads;
DROP TRIGGER row_history ON purchase.bill_receipts;
DROP TRIGGER row_history ON purchase.bills;
DROP TRIGGER row_history ON purchase.credit_applications;
DROP TRIGGER row_history ON purchase.debit_notes;
DROP TRIGGER row_history ON purchase.goods_receipts;
DROP TRIGGER row_history ON purchase.jobwork_challans;
DROP TRIGGER row_history ON purchase.material_movements;
DROP TRIGGER row_history ON purchase.materials;
DROP TRIGGER row_history ON purchase.opening_payables;
DROP TRIGGER row_history ON purchase.purchase_orders;
DROP TRIGGER row_history ON purchase.supplier_payments;
DROP TRIGGER row_history ON purchase.suppliers;
DROP TRIGGER row_history ON shared.product_category_gst_defaults;
DROP FUNCTION common.record_row_history();
DROP TABLE common.row_history;
