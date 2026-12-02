-- The receipts each bill covers (purchase design: the bill <-> receipt link), written in the bill's own
-- transaction. The receipt's detail ("which bills cover this receipt") read the bills' jsonb lines with a
-- containment probe whose GIN index row-level security cannot use (the @> operator is not LEAKPROOF):
-- it scanned the company's bills. This table is a primary-key range instead: (tenant, receipt) then the
-- bills. A bill is never edited after it is entered, so a row is written once and never changes:
-- select and insert policies only, and the application role holds SELECT and INSERT only (migration
-- 20261203010005, pg.TablePrivilegeExceptions).
--
-- Pre-launch: no backfill (GOR-M1). A development database that already holds bills is recreated
-- (BFF_API_CHANGES 5k); its receipts would otherwise list no bill.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE purchase.bill_receipts (
    tenant_id                uuid        NOT NULL,
    goods_receipt_id         uuid        NOT NULL REFERENCES purchase.goods_receipts (id),
    bill_id                  uuid        NOT NULL REFERENCES purchase.bills (id),
    created_at               timestamptz NOT NULL,
    -- the member who entered the bill
    created_by_membership_id uuid        NOT NULL,
    PRIMARY KEY (tenant_id, goods_receipt_id, bill_id)
);

ALTER TABLE purchase.bill_receipts ENABLE ROW LEVEL SECURITY;
ALTER TABLE purchase.bill_receipts FORCE ROW LEVEL SECURITY;
CREATE POLICY bill_receipts_select ON purchase.bill_receipts
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY bill_receipts_insert ON purchase.bill_receipts
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE purchase.bill_receipts IS
    'The receipts each bill covers, written with the bill (never changed). Serves a receipt''s bills by primary key. Tenant-scoped, FORCE RLS.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS purchase.bill_receipts;

-- +goose StatementEnd
