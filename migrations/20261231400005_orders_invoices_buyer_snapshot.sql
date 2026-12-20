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
DROP INDEX IF EXISTS orders.idx_orders_invoices_number_seq;
DROP INDEX IF EXISTS orders.idx_orders_invoices_customer_issued;
ALTER TABLE orders.invoices
    DROP COLUMN buyer_gstin,
    DROP COLUMN buyer_name,
    DROP COLUMN customer_lead_id;
