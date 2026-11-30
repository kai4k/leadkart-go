-- Discount and write-off approvals (backlog "approvals", design 2026-11-29).
--
-- orders.approval_requests: a member's request that someone above them allow what their own limit
-- does not cover — a quotation revision's discount (kind discount) or the write-off of an order's
-- unpaid balance (kind write_off). One pending request per quotation and per invoice. The decider is
-- never the requester. requested_value and limit_at_request are basis points for a discount and
-- paise for a write-off.
--
-- orders.write_offs: the non-GST settlement voucher (WO-0001, its own document number kind).
-- Append-only (no UPDATE policy). It never changes GSTR-1; the Sec 34 credit note stays the tax
-- route. The receivables projection subtracts it: outstanding = billed - net paid - credited -
-- written off.
--
-- The document number kinds (LB-8, ADR 0063) gain write_off: the kind CHECK is dropped and re-added
-- with the new value (a widening; no row changes).
--
-- Pre-launch: new tables and a defaulted column; nothing to backfill.

-- +goose Up
-- +goose StatementBegin

-- The key a write-off's (invoice, order) pair references, so a write-off's invoice is its order's
-- own (the primary key is (tenant_id, id); this superset of it is unique by construction).
CREATE UNIQUE INDEX uq_orders_invoices_id_order ON orders.invoices (tenant_id, id, order_id);

CREATE TABLE orders.approval_requests (
    id                       uuid        NOT NULL,
    tenant_id                uuid        NOT NULL,
    kind                     text        NOT NULL CHECK (kind IN ('discount','write_off')),
    quotation_id             uuid        NULL,
    revision_number          bigint      NULL,
    order_id                 uuid        NULL,
    invoice_id               uuid        NULL,
    requested_value          bigint      NOT NULL CHECK (requested_value > 0),
    limit_at_request         bigint      NOT NULL CHECK (limit_at_request >= 0),
    -- the requester: the member who created the request (the audit-chain column)
    created_by_membership_id uuid        NOT NULL,
    requester_rank           integer     NOT NULL,
    reason                   text        NOT NULL CHECK (char_length(reason) BETWEEN 10 AND 1000),
    state                    text        NOT NULL CHECK (state IN ('pending','approved','rejected','withdrawn','superseded')),
    decided_by_membership_id uuid        NULL,
    decided_at               timestamptz NULL,
    decision_reason          text        NOT NULL DEFAULT '' CHECK (char_length(decision_reason) <= 1000),
    write_off_id             uuid        NULL,
    created_at               timestamptz NOT NULL,
    -- The subject's human number (QT-0935, SO-1042) and customer, fixed at request time so a page
    -- of requests reads no document.
    subject_ref              text        NOT NULL CHECK (char_length(subject_ref) BETWEEN 1 AND 32),
    customer_lead_id         uuid        NOT NULL,

    PRIMARY KEY (tenant_id, id),
    CONSTRAINT chk_approval_subject CHECK (
        (kind = 'discount'  AND quotation_id IS NOT NULL AND revision_number >= 1 AND order_id IS NULL AND invoice_id IS NULL AND requested_value < 10000)
     OR (kind = 'write_off' AND order_id IS NOT NULL AND invoice_id IS NOT NULL AND quotation_id IS NULL AND revision_number IS NULL)
    ),
    CONSTRAINT chk_approval_decider_not_requester CHECK (
        decided_by_membership_id IS NULL OR decided_by_membership_id <> created_by_membership_id
    ),
    CONSTRAINT chk_approval_reject_reason CHECK (state <> 'rejected' OR char_length(decision_reason) > 0),
    CONSTRAINT chk_approval_write_off_posted CHECK (
        (kind = 'write_off' AND state = 'approved') = (write_off_id IS NOT NULL)
    ),
    FOREIGN KEY (tenant_id, quotation_id) REFERENCES orders.quotations (tenant_id, id),
    -- a write-off request's order exists, and its invoice is that order's own (MATCH SIMPLE: a
    -- discount request, whose order and invoice are NULL, is not checked)
    FOREIGN KEY (tenant_id, order_id)             REFERENCES orders.orders (tenant_id, id),
    FOREIGN KEY (tenant_id, invoice_id, order_id) REFERENCES orders.invoices (tenant_id, id, order_id)
);

-- One pending request per quotation and per invoice. The predicates name the subject column, not
-- the kind (chk_approval_subject makes them equivalent), so the decide box (kind = $1 AND pending)
-- cannot read a whole company's pending discounts through them and sort: it reads its own ordered
-- index (APR-I4).
CREATE UNIQUE INDEX uq_orders_approval_requests_pending_quotation
    ON orders.approval_requests (tenant_id, quotation_id)
    WHERE quotation_id IS NOT NULL AND state = 'pending';
CREATE UNIQUE INDEX uq_orders_approval_requests_pending_invoice
    ON orders.approval_requests (tenant_id, invoice_id)
    WHERE invoice_id IS NOT NULL AND state = 'pending';

-- The decide box: pending requests of a kind, newest first (keyset on created_at, id).
CREATE INDEX idx_orders_approval_requests_tenant_pending
    ON orders.approval_requests (tenant_id, kind, created_at DESC, id DESC)
    WHERE state = 'pending';
-- The requester's own requests, newest first.
CREATE INDEX idx_orders_approval_requests_tenant_requester
    ON orders.approval_requests (tenant_id, created_by_membership_id, created_at DESC, id DESC);
-- A quotation's requests, every state: the revision's newest (the discount summary on every
-- quotation read), its approved one (the conversion gate) and the quotation's open ones (revise,
-- reject and the conversion supersede them). Full on state, so the summary's no-state read uses it.
CREATE INDEX idx_orders_approval_requests_tenant_quotation
    ON orders.approval_requests (tenant_id, quotation_id, revision_number, created_at DESC, id DESC)
    WHERE kind = 'discount';

ALTER TABLE orders.approval_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.approval_requests FORCE  ROW LEVEL SECURITY;

CREATE POLICY orders_approval_requests_select ON orders.approval_requests
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_approval_requests_insert ON orders.approval_requests
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_approval_requests_update ON orders.approval_requests
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.approval_requests IS
    'Discount and write-off approval requests: pending -> approved | rejected | withdrawn | superseded. requested_value / limit_at_request are bps (discount) or paise (write_off). The decider is never the requester.';

CREATE TABLE orders.write_offs (
    id                      uuid        NOT NULL,
    tenant_id               uuid        NOT NULL,
    order_id                uuid        NOT NULL,
    invoice_id              uuid        NOT NULL,
    number_seq              bigint      NOT NULL CHECK (number_seq > 0),
    amount_paise            bigint      NOT NULL CHECK (amount_paise > 0),
    -- the same 10..1000 as a request's reason: one write-off form, one rule
    reason                  text        NOT NULL CHECK (char_length(reason) BETWEEN 10 AND 1000),
    approval_request_id      uuid        NULL,
    -- who posted it: the poster within their limit, or the approver who approved it
    created_by_membership_id uuid        NOT NULL,
    issued_at                timestamptz NOT NULL,

    PRIMARY KEY (tenant_id, id),
    -- the order exists, and the invoice is that order's own
    FOREIGN KEY (tenant_id, order_id)             REFERENCES orders.orders (tenant_id, id),
    FOREIGN KEY (tenant_id, invoice_id, order_id) REFERENCES orders.invoices (tenant_id, id, order_id),
    FOREIGN KEY (tenant_id, approval_request_id)  REFERENCES orders.approval_requests (tenant_id, id)
);

CREATE UNIQUE INDEX uq_orders_write_offs_number  ON orders.write_offs (tenant_id, number_seq);
CREATE UNIQUE INDEX uq_orders_write_offs_request ON orders.write_offs (tenant_id, approval_request_id)
    WHERE approval_request_id IS NOT NULL;
CREATE INDEX idx_orders_write_offs_tenant_order  ON orders.write_offs (tenant_id, order_id, issued_at, id);

ALTER TABLE orders.write_offs ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.write_offs FORCE  ROW LEVEL SECURITY;

CREATE POLICY orders_write_offs_select ON orders.write_offs
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_write_offs_insert ON orders.write_offs
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.write_offs IS
    'Write-off vouchers (WO-0001): a non-GST settlement of an unpaid balance. Append-only; never a tax credit note.';

ALTER TABLE orders.receivables
    ADD COLUMN written_off_paise bigint NOT NULL DEFAULT 0 CHECK (written_off_paise >= 0);

ALTER TABLE orders.document_number_sequences DROP CONSTRAINT document_number_sequences_kind_check;
ALTER TABLE orders.document_number_sequences ADD CONSTRAINT document_number_sequences_kind_check
    CHECK (kind IN ('quotation','sales_order','write_off'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE orders.document_number_sequences DROP CONSTRAINT document_number_sequences_kind_check;
ALTER TABLE orders.document_number_sequences ADD CONSTRAINT document_number_sequences_kind_check
    CHECK (kind IN ('quotation','sales_order'));
ALTER TABLE orders.receivables DROP COLUMN IF EXISTS written_off_paise;
DROP TABLE IF EXISTS orders.write_offs;
DROP TABLE IF EXISTS orders.approval_requests;
DROP INDEX IF EXISTS orders.uq_orders_invoices_id_order;

-- +goose StatementEnd
