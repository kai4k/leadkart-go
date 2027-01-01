-- PBI-83: purchase orders, debit notes and job-work challans keep the company and the supplier they were issued
-- with, and a supplier's bill keeps the supplier as entered. Pre-launch, so nothing is filled: a database holding
-- such rows is recreated.

-- +goose Up
SET LOCAL lock_timeout = '5s';

-- A draft order has no parties yet; placing or cancelling it records them.
ALTER TABLE purchase.purchase_orders ADD COLUMN seller jsonb, ADD COLUMN supplier jsonb;
ALTER TABLE purchase.purchase_orders
    ADD CONSTRAINT chk_purchase_orders_parties
        CHECK ((state = 'draft') = (seller IS NULL) AND (state = 'draft') = (supplier IS NULL));

ALTER TABLE purchase.debit_notes ADD COLUMN seller jsonb NOT NULL, ADD COLUMN supplier jsonb NOT NULL;
ALTER TABLE purchase.jobwork_challans ADD COLUMN seller jsonb NOT NULL, ADD COLUMN job_worker jsonb NOT NULL;
ALTER TABLE purchase.bills ADD COLUMN supplier jsonb NOT NULL;

-- A challan with nothing back yet was stored as JSON null, which ITC-04 cannot read as a list.
UPDATE purchase.jobwork_challans SET receipts = '[]' WHERE receipts = 'null';

-- +goose Down
SET LOCAL lock_timeout = '5s';
LOCK TABLE purchase.purchase_orders, purchase.debit_notes, purchase.jobwork_challans, purchase.bills IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM purchase.purchase_orders WHERE state <> 'draft')
       OR EXISTS (SELECT 1 FROM purchase.debit_notes)
       OR EXISTS (SELECT 1 FROM purchase.jobwork_challans)
       OR EXISTS (SELECT 1 FROM purchase.bills) THEN
        RAISE EXCEPTION 'cannot roll back: purchase documents hold what they were issued with, which would be lost';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END $$;
-- +goose StatementEnd
ALTER TABLE purchase.bills DROP COLUMN supplier;
ALTER TABLE purchase.jobwork_challans DROP COLUMN seller, DROP COLUMN job_worker;
ALTER TABLE purchase.debit_notes DROP COLUMN seller, DROP COLUMN supplier;
ALTER TABLE purchase.purchase_orders DROP CONSTRAINT chk_purchase_orders_parties, DROP COLUMN seller, DROP COLUMN supplier;
