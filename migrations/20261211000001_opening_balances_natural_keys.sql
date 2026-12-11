-- Opening balances are posted once per natural key (workbook importer, final review I1).
--
-- The import ledger guards an opening against a second posting by its source key only. Two rows naming
-- the same bill under different keys both posted: a duplicate in one workbook (the MARG builder suffixes
-- a repeated key with `#2`), or a re-export whose key for a bill changed. These indexes are the backstop
-- the batches already had (batch number under the product): an opening bill is one per (company, party,
-- bill number, bill date), the way MARG and Tally key a party's bill (bill numbers repeat across
-- financial years, the date tells them apart); an opening difference is one per (company, party).
--
-- The importer reads them first and answers a row that clashes as to fix (clashes_with, naming the
-- record); a clash met on the write (another commit took the key meanwhile) is a 23505 the repositories
-- map to the import's 409 conflict.
--
-- Pre-launch: nothing to backfill; a development database holding two openings of one key fails here,
-- and is recreated.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE UNIQUE INDEX uq_orders_opening_receivables_bill
    ON orders.opening_receivables (tenant_id, customer_lead_id, number, bill_date)
    WHERE kind = 'bill';
CREATE UNIQUE INDEX uq_orders_opening_receivables_difference
    ON orders.opening_receivables (tenant_id, customer_lead_id)
    WHERE kind = 'difference';

CREATE UNIQUE INDEX uq_purchase_opening_payables_bill
    ON purchase.opening_payables (tenant_id, supplier_id, number, bill_date)
    WHERE kind = 'bill';
CREATE UNIQUE INDEX uq_purchase_opening_payables_difference
    ON purchase.opening_payables (tenant_id, supplier_id)
    WHERE kind = 'difference';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX IF EXISTS purchase.uq_purchase_opening_payables_difference;
DROP INDEX IF EXISTS purchase.uq_purchase_opening_payables_bill;
DROP INDEX IF EXISTS orders.uq_orders_opening_receivables_difference;
DROP INDEX IF EXISTS orders.uq_orders_opening_receivables_bill;
-- +goose StatementEnd
