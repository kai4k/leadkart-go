-- The receipts each bill covers (purchase design: the bill <-> receipt link), written in the bill's own
-- transaction. The receipt's detail ("which bills cover this receipt") read the bills' jsonb lines with a
-- containment probe whose GIN index row-level security cannot use (the @> operator is not LEAKPROOF):
-- it scanned the company's bills. This table is a primary-key range instead: (tenant, receipt) then the
-- bills. A bill is never edited after it is entered, so a row is written once and never changes:
-- select and insert policies only.
--
-- Dev databases only; nothing is live. The INSERT fills the links of the bills a developer's database
-- already holds from those bills' own lines (this module's rows only), so the receipt detail keeps
-- answering after the probe is gone.
--
-- arch-test:data-lift-irreversible the rows are a projection of purchase.bills.lines, which the Down keeps:
-- dropping the table loses nothing a re-run of this Up cannot rebuild.

-- +goose Up
-- +goose StatementBegin

SELECT set_config('app.is_platform', 'true', true);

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

INSERT INTO purchase.bill_receipts (tenant_id, goods_receipt_id, bill_id, created_at, created_by_membership_id)
SELECT DISTINCT b.tenant_id, (l ->> 'grn_id')::uuid, b.id, b.created_at, b.created_by_membership_id
FROM   purchase.bills b
CROSS  JOIN LATERAL jsonb_array_elements(b.lines) l
WHERE  l ->> 'grn_id' IS NOT NULL
ON CONFLICT DO NOTHING;

COMMENT ON TABLE purchase.bill_receipts IS
    'The receipts each bill covers, written with the bill (never changed). Serves a receipt''s bills by primary key. Tenant-scoped, FORCE RLS.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS purchase.bill_receipts;

-- +goose StatementEnd
