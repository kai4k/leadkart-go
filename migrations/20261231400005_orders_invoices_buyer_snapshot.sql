-- +goose Up
-- The invoice list filters by customer and prints the buyer, so the invoice keeps who it billed, as CRM
-- recorded them at issue (snapshot, never re-read). Pre-launch: no backfill.
ALTER TABLE orders.invoices
    ADD COLUMN customer_lead_id uuid NOT NULL,
    ADD COLUMN buyer_name       text NOT NULL,
    ADD COLUMN buyer_gstin      text NOT NULL DEFAULT '';

-- one customer's invoices, newest first
CREATE INDEX idx_orders_invoices_customer_issued
    ON orders.invoices (tenant_id, customer_lead_id, issued_at DESC, id DESC);
-- the exact-number lookup: the printed number's trailing serial
CREATE INDEX idx_orders_invoices_number_seq
    ON orders.invoices (tenant_id, number_seq);

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- The table lock comes first: the guard then sees every invoice committed before the lock was granted, and none can be
-- issued before the columns are dropped.
LOCK TABLE orders.invoices IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): dropping the snapshot would lose who each invoice billed, so
-- it refuses while an invoice exists. is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.invoices) THEN
        RAISE EXCEPTION 'migration 20261231400005 down: invoices exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
-- +goose StatementEnd
DROP INDEX IF EXISTS orders.idx_orders_invoices_number_seq;
DROP INDEX IF EXISTS orders.idx_orders_invoices_customer_issued;
ALTER TABLE orders.invoices
    DROP COLUMN buyer_gstin,
    DROP COLUMN buyer_name,
    DROP COLUMN customer_lead_id;
