-- +goose Up
-- +goose StatementBegin
-- What an invoice freezes about its parties, payment details and terms. Pre-launch: no backfill, so this
-- fails on a database that already holds invoices. seller_gstin is a plain column (GST registers read it).
SET LOCAL lock_timeout = '5s';
ALTER TABLE orders.invoices
    ADD COLUMN seller_gstin    text  NOT NULL,
    ADD COLUMN buyer           jsonb NOT NULL,
    ADD COLUMN seller          jsonb NOT NULL,
    ADD COLUMN payment_details jsonb NOT NULL,
    ADD COLUMN terms           jsonb NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';
LOCK TABLE orders.invoices IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.invoices) THEN
        RAISE EXCEPTION 'cannot roll back: orders.invoices holds snapshots that would be lost';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END $$;
ALTER TABLE orders.invoices
    DROP COLUMN seller_gstin,
    DROP COLUMN buyer,
    DROP COLUMN seller,
    DROP COLUMN payment_details,
    DROP COLUMN terms;
-- +goose StatementEnd
