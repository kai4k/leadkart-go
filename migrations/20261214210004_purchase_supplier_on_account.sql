-- What stands to the company's credit with one supplier, defined once (lane OA review N-1): the advances of
-- its supplier payments not yet applied (on_account_paise), its opening payables below zero (an opening
-- advance or an on-account payment of the old books) and its issued debit notes that lowered no bill. The
-- supplier balance (SupplierBalance's on_account_paise, the statement's figure) and the daily due-bill alert
-- ("Rs X credit with this supplier (advances, on-account payments, debit notes) is not yet applied") both
-- read it, so the two never disagree.
--
-- A plain SQL function (STABLE, PARALLEL SAFE, not STRICT, no SET clause, SECURITY INVOKER): the tables'
-- row-level security applies to its reads. Each sum reads the supplier's rows through its (tenant_id,
-- supplier_id, ...) index: idx_purchase_payments_tenant_supplier_created,
-- idx_purchase_opening_payables_supplier, idx_purchase_dn_tenant_supplier_created.

-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION purchase.supplier_on_account_paise(p_tenant uuid, p_supplier uuid)
RETURNS bigint LANGUAGE sql STABLE PARALLEL SAFE AS $fn$
    SELECT (coalesce((SELECT sum(p.on_account_paise) FROM purchase.supplier_payments p
                      WHERE p.tenant_id = p_tenant AND p.supplier_id = p_supplier), 0)
            + coalesce((SELECT -sum(o.outstanding_paise) FROM purchase.opening_payables o
                      WHERE o.tenant_id = p_tenant AND o.supplier_id = p_supplier AND o.outstanding_paise < 0), 0)
            + coalesce((SELECT sum(d.amount_paise) FROM purchase.debit_notes d
                      WHERE d.tenant_id = p_tenant AND d.supplier_id = p_supplier AND d.bill_id IS NULL AND d.status = 'issued'), 0))::bigint
$fn$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION IF EXISTS purchase.supplier_on_account_paise(uuid, uuid);
