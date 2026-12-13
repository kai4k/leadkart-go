-- The open opening receivables imported without a number (lane OA review N-2): what
-- GET /orders/receivables?missing=bill_number lists, walked in the list's own order (due_on, document_id)
-- from its keyset, so that page costs the few numberless openings and never the company's whole
-- receivables book. The list plans custom (missing_bill_number bound true), so its filter implies this
-- predicate; the entry's kind (a bill, not a difference) is then probed by the entry's primary key.
-- A difference also has no number and sits in the index too: an opening has at most one per customer.
--
-- Pre-launch, the table is small: a plain CREATE INDEX under a short lock_timeout.

-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_orders_receivables_opening_no_number
    ON orders.receivables (tenant_id, due_on, document_id)
    WHERE document_kind = 'opening' AND invoice_number = '' AND outstanding_paise >= 1;

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX IF EXISTS orders.idx_orders_receivables_opening_no_number;
