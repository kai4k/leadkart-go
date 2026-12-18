-- AC3b fix wave (ADR 0089 sections 6 and 7): the supplier payments list reads a supplier's payments, and the payments of the suppliers a typed
-- text names, one seek at a time down an index in the sort's order (no Sort of a multi-page set): a (tenant, supplier, sort key, id) index per sort,
-- and the company's cancelled payments (a rare status) in the amount order beside the date order the earlier migration gave them.
--
-- The supplier indexes are partial on `status IS NOT NULL` (always true: the stored status is never NULL) as a tag: only the list's seeks say it, so
-- no other statement that probes a supplier's payments is planned onto them in place of the index it was designed and gated for.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_purchase_payments_supplier_date   ON purchase.supplier_payments (tenant_id, supplier_id, paid_on, id) WHERE status IS NOT NULL;
CREATE INDEX idx_purchase_payments_supplier_amount ON purchase.supplier_payments (tenant_id, supplier_id, amount_paise, id) WHERE status IS NOT NULL;
CREATE INDEX idx_purchase_payments_cancelled_amount ON purchase.supplier_payments (tenant_id, amount_paise, id) WHERE status = 'cancelled';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX purchase.idx_purchase_payments_cancelled_amount;
DROP INDEX purchase.idx_purchase_payments_supplier_amount;
DROP INDEX purchase.idx_purchase_payments_supplier_date;
-- +goose StatementEnd
