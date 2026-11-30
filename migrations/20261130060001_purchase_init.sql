-- LeadKart Go — Purchase module init (purchase-design.md, owner answers 2026-11-30).
--
-- The buy side of a PCD company: suppliers (contract manufacturers, packing-material makers),
-- packing material as stock, purchase orders, goods receipts (GRN), purchase bills with GST input,
-- supplier payments (bill-wise), debit notes (returns to the supplier) and job-work challans
-- (material sent to a job worker, balance, ITC-04).
--
-- Documents keep their lines as jsonb: a document is written whole under one row lock and read
-- whole; the only aggregations over lines (billed quantity of a receipt, job-work balance, ITC-04)
-- use jsonb_to_recordset. Every mutable row carries version. Nothing is deleted: a supplier or a
-- material is active or inactive (ADR 0073); documents are never removed.
--
-- Stock itself stays in Inventory: a goods receipt writes batches and inbound movements through
-- Inventory's own command in the same transaction (ADR 0072 shape). Packing material has no batch
-- in Inventory; its quantity lives here (purchase.materials, purchase.material_movements).
--
-- Table/schema grants come in 20261130060002_purchase_grants.sql.
--
-- +goose Up
-- +goose StatementBegin

CREATE SCHEMA IF NOT EXISTS purchase;

-- One gap-free counter per (company, document kind): PO, GRN, PB, PAY, DN, JW.
CREATE TABLE purchase.document_counters (
    tenant_id uuid   NOT NULL,
    kind      text   NOT NULL CHECK (kind IN ('purchase_order','goods_receipt','bill','payment','debit_note','job_work')),
    last_used bigint NOT NULL DEFAULT 0 CHECK (last_used >= 0),
    -- who opened the counter: the author of the first document of the kind
    created_by_membership_id uuid NOT NULL,
    PRIMARY KEY (tenant_id, kind)
);

CREATE TABLE purchase.suppliers (
    id                  uuid        PRIMARY KEY,
    tenant_id           uuid        NOT NULL,
    name                text        NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    kind                text        NOT NULL CHECK (kind IN ('manufacturer','packing','other')),
    gstin               text        NULL CHECK (gstin IS NULL OR length(gstin) = 15),
    pan                 text        NULL CHECK (pan IS NULL OR length(pan) = 10),
    state_code          varchar(2)  NOT NULL CHECK (state_code ~ '^[0-9]{2}$'),
    address             text        NOT NULL DEFAULT '' CHECK (length(address) <= 500),
    phone               text        NOT NULL DEFAULT '' CHECK (length(phone) <= 30),
    email               text        NOT NULL DEFAULT '' CHECK (length(email) <= 200),
    payment_terms_days  integer     NOT NULL DEFAULT 0 CHECK (payment_terms_days BETWEEN 0 AND 365),
    msme_udyam          text        NOT NULL DEFAULT '' CHECK (length(msme_udyam) <= 30),
    msme_category       text        NOT NULL DEFAULT '' CHECK (msme_category IN ('','micro','small','medium')),
    drug_licence        text        NOT NULL DEFAULT '' CHECK (length(drug_licence) <= 100),
    mfg_licence         text        NOT NULL DEFAULT '' CHECK (length(mfg_licence) <= 100),
    is_active           boolean     NOT NULL DEFAULT true,
    version             bigint      NOT NULL DEFAULT 0,
    created_at          timestamptz NOT NULL,
    updated_at          timestamptz NOT NULL,
    created_by_membership_id uuid   NOT NULL,
    -- a manufacturer is only as good as its licences: they are stamped on every batch it supplies
    CHECK (kind <> 'manufacturer' OR (drug_licence <> '' AND mfg_licence <> ''))
);
-- one LIVE GSTIN per company
CREATE UNIQUE INDEX uq_purchase_suppliers_live_gstin ON purchase.suppliers (tenant_id, gstin) WHERE gstin IS NOT NULL AND is_active;
CREATE INDEX idx_purchase_suppliers_tenant_created ON purchase.suppliers (tenant_id, created_at DESC, id DESC);
-- the picker: active first, then by name
CREATE INDEX idx_purchase_suppliers_picker ON purchase.suppliers (tenant_id, is_active DESC, lower(name), id);

CREATE TABLE purchase.materials (
    id                uuid        PRIMARY KEY,
    tenant_id         uuid        NOT NULL,
    name              text        NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    name_key          text        NOT NULL,
    unit              text        NOT NULL CHECK (length(unit) BETWEEN 1 AND 20),
    hsn               text        NOT NULL DEFAULT '' CHECK (length(hsn) <= 8),
    gst_rate_bps      integer     NOT NULL DEFAULT 0 CHECK (gst_rate_bps BETWEEN 0 AND 2800),
    reorder_level     bigint      NOT NULL DEFAULT 0 CHECK (reorder_level >= 0),
    quantity_on_hand  bigint      NOT NULL DEFAULT 0 CHECK (quantity_on_hand >= 0),
    is_active         boolean     NOT NULL DEFAULT true,
    version           bigint      NOT NULL DEFAULT 0,
    created_at        timestamptz NOT NULL,
    updated_at        timestamptz NOT NULL,
    created_by_membership_id uuid NOT NULL,
    UNIQUE (tenant_id, name_key)
);
CREATE INDEX idx_purchase_materials_tenant_created ON purchase.materials (tenant_id, created_at DESC, id DESC);

-- The packing-material ledger: append-only, signed quantities.
CREATE TABLE purchase.material_movements (
    id                uuid        PRIMARY KEY,
    tenant_id         uuid        NOT NULL,
    material_id       uuid        NOT NULL REFERENCES purchase.materials (id),
    kind              text        NOT NULL CHECK (kind IN ('receipt','job_work_out','job_work_in','adjustment')),
    quantity          bigint      NOT NULL CHECK (quantity <> 0),
    on_hand_after     bigint      NOT NULL CHECK (on_hand_after >= 0),
    reference         text        NOT NULL DEFAULT '' CHECK (length(reference) <= 200),
    occurred_at       timestamptz NOT NULL,
    created_by_membership_id uuid NOT NULL
);
CREATE INDEX idx_purchase_material_movements_material ON purchase.material_movements (tenant_id, material_id, occurred_at DESC, id DESC);

CREATE TABLE purchase.purchase_orders (
    id            uuid        PRIMARY KEY,
    tenant_id     uuid        NOT NULL,
    number_seq    bigint      NOT NULL CHECK (number_seq > 0),
    supplier_id   uuid        NOT NULL REFERENCES purchase.suppliers (id),
    state         text        NOT NULL CHECK (state IN ('draft','placed','part_received','received','short_closed','cancelled')),
    expected_on   date        NULL,
    notes         text        NOT NULL DEFAULT '' CHECK (length(notes) <= 1000),
    reason        text        NOT NULL DEFAULT '' CHECK (length(reason) <= 500),
    lines         jsonb       NOT NULL,
    total_paise   bigint      NOT NULL CHECK (total_paise >= 0),
    version       bigint      NOT NULL DEFAULT 0,
    created_at    timestamptz NOT NULL,
    updated_at    timestamptz NOT NULL,
    created_by_membership_id uuid NOT NULL,
    UNIQUE (tenant_id, number_seq)
);
CREATE INDEX idx_purchase_po_tenant_created ON purchase.purchase_orders (tenant_id, created_at DESC, id DESC);
CREATE INDEX idx_purchase_po_tenant_supplier_created ON purchase.purchase_orders (tenant_id, supplier_id, created_at DESC, id DESC);
-- the open orders (awaiting receipt) are a small slice of the history: by expected date for the summary,
-- newest first for the list
CREATE INDEX idx_purchase_po_awaiting ON purchase.purchase_orders (tenant_id, expected_on NULLS LAST, id) WHERE state IN ('placed','part_received');
CREATE INDEX idx_purchase_po_awaiting_created ON purchase.purchase_orders (tenant_id, created_at DESC, id DESC) WHERE state IN ('placed','part_received');

CREATE TABLE purchase.goods_receipts (
    id                 uuid        PRIMARY KEY,
    tenant_id          uuid        NOT NULL,
    number_seq         bigint      NOT NULL CHECK (number_seq > 0),
    supplier_id        uuid        NOT NULL REFERENCES purchase.suppliers (id),
    purchase_order_id  uuid        NULL REFERENCES purchase.purchase_orders (id),
    supplier_ref       text        NOT NULL CHECK (length(supplier_ref) BETWEEN 1 AND 100),
    received_on        date        NOT NULL,
    -- nothing_to_bill: every unit was rejected, so no bill will ever take the receipt
    billing            text        NOT NULL DEFAULT 'unbilled' CHECK (billing IN ('unbilled','part_billed','billed','nothing_to_bill')),
    notes              text        NOT NULL DEFAULT '' CHECK (length(notes) <= 1000),
    lines              jsonb       NOT NULL,
    version            bigint      NOT NULL DEFAULT 0,
    created_at         timestamptz NOT NULL,
    created_by_membership_id uuid  NOT NULL,
    UNIQUE (tenant_id, number_seq)
);
CREATE INDEX idx_purchase_grn_tenant_created ON purchase.goods_receipts (tenant_id, created_at DESC, id DESC);
CREATE INDEX idx_purchase_grn_tenant_supplier_created ON purchase.goods_receipts (tenant_id, supplier_id, created_at DESC, id DESC);
CREATE INDEX idx_purchase_grn_po ON purchase.goods_receipts (tenant_id, purchase_order_id) WHERE purchase_order_id IS NOT NULL;
-- receipts pending for bill: a small slice of the history, listed newest first
CREATE INDEX idx_purchase_grn_to_bill ON purchase.goods_receipts (tenant_id, created_at DESC, id DESC) WHERE billing IN ('unbilled','part_billed');
-- which receipt took stock into a batch (a return to the supplier is valued from that receipt line)
CREATE INDEX idx_purchase_grn_lines_gin ON purchase.goods_receipts USING gin (lines jsonb_path_ops);

-- The last purchase of each item (its supplier, rate and date), a projection written in the receipt's own
-- transaction: the reorder suggestions read it by primary key. (A jsonb containment probe of the receipts'
-- lines cannot use its GIN index under row-level security: jsonb @> is not leakproof.)
CREATE TABLE purchase.item_last_purchases (
    tenant_id        uuid        NOT NULL,
    kind             text        NOT NULL CHECK (kind IN ('product','material')),
    item_id          uuid        NOT NULL,
    supplier_id      uuid        NOT NULL REFERENCES purchase.suppliers (id),
    rate_paise       bigint      NOT NULL CHECK (rate_paise >= 0),
    received_on      date        NOT NULL,
    goods_receipt_id uuid        NOT NULL REFERENCES purchase.goods_receipts (id),
    version          bigint      NOT NULL DEFAULT 0,
    updated_at       timestamptz NOT NULL,
    created_by_membership_id uuid NOT NULL,
    PRIMARY KEY (tenant_id, kind, item_id)
);

-- The dedup ledger of the daily purchase alerts (an order past its expected date, a bill coming due): one
-- row per (kind, order or bill, business day), written in the same transaction as the alert's outbox row.
CREATE TABLE purchase.alert_emissions (
    tenant_id    uuid NOT NULL,
    kind         text NOT NULL CHECK (kind IN ('order_overdue','bill_due')),
    subject_id   uuid NOT NULL,
    emission_key text NOT NULL CHECK (length(emission_key) BETWEEN 1 AND 100),
    emitted_on   date NOT NULL,
    -- NULL: the daily scan writes the row, no member does
    created_by_membership_id uuid NULL,
    PRIMARY KEY (tenant_id, kind, subject_id, emission_key)
);

-- The duplicate guard of goods in: one row per (supplier, supplier challan or invoice, delivered line).
-- Both the purchase team and the godown book goods in; the same delivery is booked once. line_key is the
-- order line and batch received, or (without an order) the item and batch. Written in the receipt's
-- transaction; append-only like the receipt.
CREATE TABLE purchase.goods_receipt_keys (
    tenant_id        uuid   NOT NULL,
    supplier_id      uuid   NOT NULL REFERENCES purchase.suppliers (id),
    ref_key          text   NOT NULL CHECK (length(ref_key) BETWEEN 1 AND 100),
    line_key         text   NOT NULL CHECK (length(line_key) BETWEEN 1 AND 300),
    goods_receipt_id uuid   NOT NULL REFERENCES purchase.goods_receipts (id),
    number_seq       bigint NOT NULL CHECK (number_seq > 0),
    created_by_membership_id uuid NOT NULL,
    PRIMARY KEY (tenant_id, supplier_id, ref_key, line_key)
);

CREATE TABLE purchase.bills (
    id                  uuid        PRIMARY KEY,
    tenant_id           uuid        NOT NULL,
    number_seq          bigint      NOT NULL CHECK (number_seq > 0),
    supplier_id         uuid        NOT NULL REFERENCES purchase.suppliers (id),
    invoice_no          text        NOT NULL CHECK (length(invoice_no) BETWEEN 1 AND 100),
    invoice_key         text        NOT NULL,
    fiscal_year         text        NOT NULL CHECK (fiscal_year ~ '^[0-9]{4}-[0-9]{2}$'),
    bill_date           date        NOT NULL,
    due_on              date        NOT NULL,
    review              text        NOT NULL CHECK (review IN ('ok','needs_review')),
    itc_eligible        boolean     NOT NULL DEFAULT true,
    supplier_state      varchar(2)  NOT NULL,
    company_state       varchar(2)  NOT NULL,
    lines               jsonb       NOT NULL,
    taxable_paise       bigint      NOT NULL CHECK (taxable_paise >= 0),
    cgst_paise          bigint      NOT NULL CHECK (cgst_paise >= 0),
    sgst_paise          bigint      NOT NULL CHECK (sgst_paise >= 0),
    igst_paise          bigint      NOT NULL CHECK (igst_paise >= 0),
    -- the supplier's invoice total less the lines and their tax: within a rupee each way
    round_off_paise     bigint      NOT NULL DEFAULT 0 CHECK (round_off_paise BETWEEN -100 AND 100),
    total_paise         bigint      NOT NULL CHECK (total_paise >= 0),
    paid_paise          bigint      NOT NULL DEFAULT 0 CHECK (paid_paise >= 0),
    debited_paise       bigint      NOT NULL DEFAULT 0 CHECK (debited_paise >= 0),
    outstanding_paise   bigint      NOT NULL CHECK (outstanding_paise >= 0),
    -- who released a bill held for a rate variance (maker-checker: never its creator)
    variance_accepted_by_membership_id uuid NULL,
    variance_accepted_at timestamptz NULL,
    version             bigint      NOT NULL DEFAULT 0,
    created_at          timestamptz NOT NULL,
    updated_at          timestamptz NOT NULL,
    created_by_membership_id uuid   NOT NULL,
    UNIQUE (tenant_id, number_seq),
    -- the same supplier bill cannot be entered twice in a fiscal year
    UNIQUE (tenant_id, supplier_id, invoice_key, fiscal_year),
    CHECK (paid_paise + debited_paise + outstanding_paise = total_paise),
    CHECK (total_paise = taxable_paise + cgst_paise + sgst_paise + igst_paise + round_off_paise),
    CHECK (variance_accepted_by_membership_id IS NULL OR variance_accepted_by_membership_id <> created_by_membership_id)
);
CREATE INDEX idx_purchase_bills_tenant_created ON purchase.bills (tenant_id, created_at DESC, id DESC);
CREATE INDEX idx_purchase_bills_tenant_supplier_created ON purchase.bills (tenant_id, supplier_id, created_at DESC, id DESC);
-- which bills cover a receipt (jsonb containment on the billed lines)
CREATE INDEX idx_purchase_bills_lines_gin ON purchase.bills USING gin (lines jsonb_path_ops);
-- the payables projection: unpaid bills by due date
CREATE INDEX idx_purchase_bills_payables ON purchase.bills (tenant_id, due_on, id) WHERE outstanding_paise > 0;

CREATE TABLE purchase.supplier_payments (
    id                uuid        PRIMARY KEY,
    tenant_id         uuid        NOT NULL,
    number_seq        bigint      NOT NULL CHECK (number_seq > 0),
    supplier_id       uuid        NOT NULL REFERENCES purchase.suppliers (id),
    amount_paise      bigint      NOT NULL CHECK (amount_paise > 0),
    method            text        NOT NULL CHECK (method IN ('neft','rtgs','upi','cheque','cash')),
    reference         text        NOT NULL DEFAULT '' CHECK (length(reference) <= 100),
    paid_on           date        NOT NULL,
    allocations       jsonb       NOT NULL,
    -- what is not yet set against a bill: an advance, applied later under the bills' locks
    on_account_paise  bigint      NOT NULL CHECK (on_account_paise >= 0 AND on_account_paise <= amount_paise),
    version           bigint      NOT NULL DEFAULT 0,
    created_at        timestamptz NOT NULL,
    created_by_membership_id uuid NOT NULL,
    UNIQUE (tenant_id, number_seq)
);
CREATE INDEX idx_purchase_payments_tenant_created ON purchase.supplier_payments (tenant_id, created_at DESC, id DESC);
CREATE INDEX idx_purchase_payments_tenant_supplier_created ON purchase.supplier_payments (tenant_id, supplier_id, created_at DESC, id DESC);

CREATE TABLE purchase.debit_notes (
    id                 uuid        PRIMARY KEY,
    tenant_id          uuid        NOT NULL,
    number_seq         bigint      NOT NULL CHECK (number_seq > 0),
    supplier_id        uuid        NOT NULL REFERENCES purchase.suppliers (id),
    bill_id            uuid        NULL REFERENCES purchase.bills (id),
    reason             text        NOT NULL CHECK (reason IN ('expired','damaged','short','rate_difference')),
    supplier_credit_ref text       NOT NULL DEFAULT '' CHECK (length(supplier_credit_ref) <= 100),
    lines              jsonb       NOT NULL,
    -- the value and the GST by head of the note (the ITC reversal and GSTR read them)
    taxable_paise      bigint      NOT NULL CHECK (taxable_paise > 0),
    cgst_paise         bigint      NOT NULL DEFAULT 0 CHECK (cgst_paise >= 0),
    sgst_paise         bigint      NOT NULL DEFAULT 0 CHECK (sgst_paise >= 0),
    igst_paise         bigint      NOT NULL DEFAULT 0 CHECK (igst_paise >= 0),
    amount_paise       bigint      NOT NULL CHECK (amount_paise > 0),
    version            bigint      NOT NULL DEFAULT 0,
    created_at         timestamptz NOT NULL,
    created_by_membership_id uuid  NOT NULL,
    UNIQUE (tenant_id, number_seq),
    CHECK (amount_paise = taxable_paise + cgst_paise + sgst_paise + igst_paise)
);
CREATE INDEX idx_purchase_dn_tenant_created ON purchase.debit_notes (tenant_id, created_at DESC, id DESC);
CREATE INDEX idx_purchase_dn_tenant_supplier_created ON purchase.debit_notes (tenant_id, supplier_id, created_at DESC, id DESC);

-- Job work: material sent to a contract manufacturer on a challan, what comes back, the balance.
CREATE TABLE purchase.jobwork_challans (
    id             uuid        PRIMARY KEY,
    tenant_id      uuid        NOT NULL,
    number_seq     bigint      NOT NULL CHECK (number_seq > 0),
    job_worker_id  uuid        NOT NULL REFERENCES purchase.suppliers (id),
    challan_date   date        NOT NULL,
    purpose        text        NOT NULL DEFAULT '' CHECK (length(purpose) <= 500),
    state          text        NOT NULL CHECK (state IN ('open','closed')),
    lines          jsonb       NOT NULL,
    receipts       jsonb       NOT NULL DEFAULT '[]'::jsonb,
    total_value_paise bigint   NOT NULL CHECK (total_value_paise >= 0),
    version        bigint      NOT NULL DEFAULT 0,
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL,
    created_by_membership_id uuid  NOT NULL,
    UNIQUE (tenant_id, number_seq)
);
CREATE INDEX idx_purchase_jw_tenant_created ON purchase.jobwork_challans (tenant_id, created_at DESC, id DESC);
CREATE INDEX idx_purchase_jw_tenant_worker_date ON purchase.jobwork_challans (tenant_id, job_worker_id, challan_date, id);
CREATE INDEX idx_purchase_jw_tenant_date ON purchase.jobwork_challans (tenant_id, challan_date, id);
-- ITC-04 table 5A: the challans a receipt of the period can be on (changed since the period began)
CREATE INDEX idx_purchase_jw_tenant_updated ON purchase.jobwork_challans (tenant_id, updated_at);

DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['document_counters','suppliers','materials','material_movements','purchase_orders',
                             'goods_receipts','goods_receipt_keys','item_last_purchases','alert_emissions','bills','supplier_payments','debit_notes','jobwork_challans']
    LOOP
        EXECUTE format('ALTER TABLE purchase.%I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE purchase.%I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY %I ON purchase.%I FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform())', t || '_select', t);
        EXECUTE format('CREATE POLICY %I ON purchase.%I FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform())', t || '_insert', t);
        EXECUTE format('CREATE POLICY %I ON purchase.%I FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform()) WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform())', t || '_update', t);
        EXECUTE format('CREATE POLICY %I ON purchase.%I FOR DELETE USING (tenant_id = app.current_tenant() OR app.is_platform())', t || '_delete', t);
    END LOOP;
END
$$;

COMMENT ON SCHEMA purchase IS 'Purchase module: suppliers, packing material, POs, goods receipts, bills, supplier payments, debit notes, job work.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP SCHEMA IF EXISTS purchase CASCADE;

-- +goose StatementEnd
