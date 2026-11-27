-- G5b LB-8: human numbers on quotations and sales orders (QT-0935, SO-1042).
--
-- One counter per (company, kind), incremented by the transaction that creates the document, so a
-- create that rolls back gives its number back and the sequence of a company has no hole. The
-- statutory documents (invoice, credit note) keep their per-financial-year counters in
-- orders.invoice_number_sequences; these never reset, because an order is not a fiscal document.
--
-- The number is stored as its sequence value (number_seq); the display form is derived (a prefix and
-- a zero-padded value), so a change of format never rewrites a row. Unique per company.
--
-- Pre-launch: no document exists yet, so the columns are NOT NULL with no default and nothing is
-- numbered retroactively.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE orders.document_number_sequences (
    tenant_id uuid   NOT NULL,
    kind      text   NOT NULL CHECK (kind IN ('quotation','sales_order')),
    last_used bigint NOT NULL DEFAULT 0 CHECK (last_used >= 0),

    PRIMARY KEY (tenant_id, kind)
);

ALTER TABLE orders.document_number_sequences ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.document_number_sequences FORCE  ROW LEVEL SECURITY;

CREATE POLICY orders_document_seq_select ON orders.document_number_sequences
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_document_seq_insert ON orders.document_number_sequences
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_document_seq_update ON orders.document_number_sequences
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.document_number_sequences IS
    'Gap-free QT-/SO- counters per (tenant, kind). The allocator upserts last_used + 1 inside the document''s own transaction; rollback gives the number back (LB-8).';

ALTER TABLE orders.quotations ADD COLUMN number_seq bigint NOT NULL CHECK (number_seq > 0);
ALTER TABLE orders.orders     ADD COLUMN number_seq bigint NOT NULL CHECK (number_seq > 0);

CREATE UNIQUE INDEX uq_orders_quotations_tenant_number ON orders.quotations (tenant_id, number_seq);
CREATE UNIQUE INDEX uq_orders_orders_tenant_number     ON orders.orders     (tenant_id, number_seq);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS orders.uq_orders_orders_tenant_number;
DROP INDEX IF EXISTS orders.uq_orders_quotations_tenant_number;
ALTER TABLE orders.orders     DROP COLUMN IF EXISTS number_seq;
ALTER TABLE orders.quotations DROP COLUMN IF EXISTS number_seq;
DROP TABLE IF EXISTS orders.document_number_sequences;

-- +goose StatementEnd
