-- Purchase list search (`q` on the supplier, order, receipt, bill, debit-note and challan lists): the
-- typed text is a document number or the start of the supplier's name. The name match is the CRM lead
-- search's (migration 20261126100033, LB-10): lower(), LIKE and the trigram operators are not LEAKPROOF,
-- so under row-level security no index on lower(name) or trigram index can serve them; a range over a
-- stored, lower-cased, trimmed copy of the name in byte order (COLLATE "C") is plain btree comparisons,
-- which RLS lets an index serve: name_key >= 'sun' AND name_key < 'sun' || U+10FFFF is exactly
-- "starts with sun". The matching suppliers' ids then narrow each document list through its existing
-- (tenant, supplier, created_at) index.
--
-- Additive generated column (it can never drift from name) and index; pre-launch, the table is small.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE purchase.suppliers
    ADD COLUMN name_key text COLLATE "C" GENERATED ALWAYS AS (lower(btrim(name))) STORED;

CREATE INDEX idx_purchase_suppliers_tenant_name_key
    ON purchase.suppliers (tenant_id, name_key, id);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS purchase.idx_purchase_suppliers_tenant_name_key;
ALTER TABLE purchase.suppliers DROP COLUMN IF EXISTS name_key;

-- +goose StatementEnd
