-- A supplier's statement leaves a cancelled payment out (apply-credit spec 2026-12-14: kept on the payment
-- list with its number, its money no longer counted), and walks each document a LIMIT 1 seek at a time
-- (lane PL, migration 20261214500002). A condition the seek's index neither bounds nor carries as its
-- predicate is a Filter, and one seek then reads past every cancelled payment of the supplier: the read is
-- bounded by the history, not the page (TestPurchaseListPages_ReadTheirPageInOrder, red on a Filter in a
-- seek). This index carries the statement's literal condition as its predicate, as
-- idx_purchase_dn_supplier_statement does for the debit notes:
--
--   a supplier's statement payments    (tenant, supplier, created DESC, id DESC) WHERE cancelled_at IS NULL
--     the payment list itself (cancelled ones too) keeps idx_purchase_payments_tenant_supplier_created.
--
-- Pre-launch: plain CREATE INDEX, nothing to backfill.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_purchase_payments_supplier_statement ON purchase.supplier_payments (tenant_id, supplier_id, created_at DESC, id DESC)
    WHERE cancelled_at IS NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX purchase.idx_purchase_payments_supplier_statement;
-- +goose StatementEnd
