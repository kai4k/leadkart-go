-- Opening receivables (workbook importer, Task 9; spec "Opening balances", rulings 16 and 17).
--
-- orders.opening_receivables holds what customers owed on the day a company moved to LeadKart, from its
-- old books: one row per open customer bill (`bill`, with its number) and one `difference` entry where a
-- customer's ledger total differs from its open bills. Each is posted once by an import and never
-- changed: there is no UPDATE or DELETE policy, so under FORCE ROW LEVEL SECURITY the application can
-- only insert and read them. A negative open amount is an opening credit (an advance received).
--
-- They count like invoices, so the receivables projection now holds two kinds of document:
--   * orders.receivables is re-keyed (tenant_id, document_kind, document_id). The two key columns are
--     GENERATED from the document's own id (invoice_id or opening_receivable_id, exactly one is set), so
--     the key can never disagree with the row and nothing has to be filled in for the rows already there;
--   * invoice_id and order_id become NULL for an opening row (a CHECK ties them together); an opening
--     row's billed amount is its open amount (negative for a credit) and it carries no credit notes,
--     write-offs, bounce charges or cheques (ruling 17: openings take payments, not cheque allocations);
--   * the open-due and per-customer indexes are rebuilt on document_id under their old names, so every
--     list, ageing and total reads openings with invoices; a credit (outstanding < 0) is outside the
--     `outstanding_paise >= 1` part, so it is never listed or aged (ruling 16); the balance and the
--     credit exposure add it through the per-customer index and, for the customers list, a partial index
--     of the open credits.
--
-- orders.payments gains opening_receivable_id: a receipt pays an order or an opening receivable, exactly
-- one (CHECK), never by a cheque's clearance, and only `full` or `refund`.
--
-- Authorship (ADR 0080): an import LeadKart staff run inside the company's operator scope has no
-- membership there, so an opening (and its receivables row) names the operator's person instead: the
-- projection's created_by_membership_id becomes NULL-able, with operator_person_id, exactly one set.
--
-- Never deleted or rewritten (ADR 0071): 20261210040003_opening_balances_kept takes UPDATE and DELETE on
-- orders.opening_receivables away from the application role.
--
-- Pre-launch: nothing is backfilled; the generated columns compute for any row a development database
-- holds.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE orders.opening_receivables (
    id                       uuid        NOT NULL,
    tenant_id                uuid        NOT NULL,
    -- the CRM lead who owes it (a wire-stable id, not a foreign key: ADR 0001)
    customer_lead_id         uuid        NOT NULL,
    kind                     text        NOT NULL CHECK (kind IN ('bill', 'difference')),
    number                   text        NOT NULL CHECK (length(number) <= 100),
    bill_date                date        NOT NULL,
    due_on                   date        NOT NULL,
    terms_days               integer     NOT NULL CHECK (terms_days BETWEEN 0 AND 365),
    -- the bill's full amount when the old books had it: information only
    bill_amount_paise        bigint      NULL,
    -- open at the cut-over: positive is owed, negative an advance received
    open_paise               bigint      NOT NULL CHECK (open_paise <> 0),
    import_id                uuid        NOT NULL,
    created_at               timestamptz NOT NULL,
    -- the member who posted it, or the LeadKart operator's person when staff imported inside the
    -- company's operator scope without a membership there (ADR 0080), exactly one
    created_by_membership_id uuid        NULL,
    operator_person_id       uuid        NULL,

    PRIMARY KEY (tenant_id, id),
    CONSTRAINT orders_opening_receivables_author_check CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1),
    CONSTRAINT orders_opening_receivables_bill_number_check CHECK (kind = 'difference' OR number <> ''),
    CONSTRAINT orders_opening_receivables_due_check CHECK (due_on >= bill_date)
);

-- A customer's openings: the payments of a rep's scope on the Home reach them by customer.
CREATE INDEX idx_orders_opening_receivables_customer
    ON orders.opening_receivables (tenant_id, customer_lead_id);

ALTER TABLE orders.opening_receivables ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.opening_receivables FORCE  ROW LEVEL SECURITY;

-- Posted once and never changed or deleted: SELECT and INSERT policies only.
CREATE POLICY orders_opening_receivables_select ON orders.opening_receivables
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_opening_receivables_insert ON orders.opening_receivables
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

-- ---- the receivables projection: two kinds of document ---------------------------------------------

ALTER TABLE orders.receivables
    ADD COLUMN opening_receivable_id uuid NULL,
    ADD COLUMN operator_person_id uuid NULL,
    ADD COLUMN document_kind varchar(16) NOT NULL GENERATED ALWAYS AS (CASE WHEN invoice_id IS NOT NULL THEN 'invoice' ELSE 'opening' END) STORED,
    ADD COLUMN document_id   uuid NOT NULL GENERATED ALWAYS AS (COALESCE(invoice_id, opening_receivable_id)) STORED;

ALTER TABLE orders.receivables DROP CONSTRAINT receivables_pkey;
ALTER TABLE orders.receivables
    ALTER COLUMN invoice_id DROP NOT NULL,
    ALTER COLUMN order_id   DROP NOT NULL,
    ALTER COLUMN created_by_membership_id DROP NOT NULL;
ALTER TABLE orders.receivables ADD PRIMARY KEY (tenant_id, document_kind, document_id);
-- the invoice-keyed reads (one receivable, the due-date and reminder writers) probe this key
ALTER TABLE orders.receivables ADD CONSTRAINT uq_orders_receivables_invoice UNIQUE (tenant_id, invoice_id);

ALTER TABLE orders.receivables ADD CONSTRAINT orders_receivables_one_document_check
    CHECK (num_nonnulls(invoice_id, opening_receivable_id) = 1 AND (invoice_id IS NULL) = (order_id IS NULL));
-- the row's author is its document's: a member, or the operator's person of an opening staff imported
ALTER TABLE orders.receivables ADD CONSTRAINT orders_receivables_author_check
    CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1);
-- an opening carries no credit note, write-off, bounce charge or cheque; only an opening may be billed
-- below zero (a credit)
ALTER TABLE orders.receivables ADD CONSTRAINT orders_receivables_opening_check
    CHECK (opening_receivable_id IS NULL
           OR (credited_paise = 0 AND written_off_paise = 0 AND charges_paise = 0 AND in_cheques_paise = 0));
ALTER TABLE orders.receivables DROP CONSTRAINT receivables_billed_paise_check;
ALTER TABLE orders.receivables ADD CONSTRAINT receivables_billed_paise_check
    CHECK (billed_paise >= 0 OR opening_receivable_id IS NOT NULL);
ALTER TABLE orders.receivables ADD CONSTRAINT fk_orders_receivables_opening
    FOREIGN KEY (tenant_id, opening_receivable_id) REFERENCES orders.opening_receivables (tenant_id, id);

-- The open-due walk (list, ageing, Home totals, the scan) and the per-customer read, on the document id.
DROP INDEX orders.idx_orders_receivables_tenant_open_due;
CREATE INDEX idx_orders_receivables_tenant_open_due
    ON orders.receivables (tenant_id, due_on, document_id)
    WHERE outstanding_paise >= 1;
DROP INDEX orders.idx_orders_receivables_customer;
CREATE INDEX idx_orders_receivables_customer
    ON orders.receivables (customer_lead_id, tenant_id, document_id);
-- The open opening credits of a company, per customer: the customers that have one are the only ones whose
-- openings a credit covers (m16), and the customers list nets them into the balance. A credit is an
-- opening imported below zero (billed_paise < 0: only an opening may be) that still stands; an opening or
-- an invoice paid past what it owed is not one: the overpayment is ignored, as an order's always was.
CREATE INDEX idx_orders_receivables_tenant_credits
    ON orders.receivables (tenant_id, customer_lead_id)
    WHERE billed_paise < 0 AND outstanding_paise < 0;
-- One customer's openings, oldest due first: the cover below reads them in its own order, bounded by the
-- customer's openings (never its invoice history), index-only.
CREATE INDEX idx_orders_receivables_openings
    ON orders.receivables (tenant_id, customer_lead_id, due_on, document_id) INCLUDE (outstanding_paise, billed_paise)
    WHERE document_kind = 'opening';

-- The part of each open opening receivable of ONE customer that the customer's opening credits cover
-- (preflight m16, superseding ruling 16's "never allocated" for the ageing and overdue reads): read-side,
-- oldest first by (due_on, document_id), against the customer's open OPENING receivables only; no
-- allocation is recorded. With a credit of 1,000 and openings of 600 (older) and 800 open, the 600 is
-- covered whole and 400 of the 800 is left. A credit is an opening imported below zero that still stands,
-- never more than it was imported at (a receipt against it is an overpayment, ignored as an order's is);
-- an opening or an invoice paid past what it owed is not a credit.
--
-- Set-based: one pass over the customer's openings through idx_orders_receivables_openings, in the
-- index's order (a running sum, no sort), answering only the openings the credit reaches; a customer with
-- no credit answers nothing. A plain SQL set-returning function (STABLE, not STRICT, no SET clause): the
-- planner inlines it into the calling statement, so it is planned, costed and EXPLAIN-gated with its
-- caller, and the receivables' row-level security applies (SECURITY INVOKER). Callers evaluate it once
-- per customer: the aggregates for the customers holding a credit (idx_orders_receivables_tenant_credits),
-- a page or a single opening for the rows they show.
CREATE FUNCTION orders.opening_cover(p_tenant uuid, p_customer uuid)
RETURNS TABLE (document_id uuid, applied_paise bigint) LANGUAGE sql STABLE PARALLEL SAFE AS $fn$
    SELECT x.document_id, LEAST(x.outstanding_paise, x.credit - (x.running - x.outstanding_paise))::bigint
    FROM (
        SELECT o.document_id, o.outstanding_paise,
               (SUM(o.outstanding_paise) FILTER (WHERE o.outstanding_paise >= 1)
                   OVER (ORDER BY o.due_on, o.document_id))::bigint AS running,
               (COALESCE(-SUM(GREATEST(o.outstanding_paise, o.billed_paise))
                   FILTER (WHERE o.billed_paise < 0 AND o.outstanding_paise < 0) OVER (), 0))::bigint AS credit
        FROM   orders.receivables o
        WHERE  o.tenant_id = p_tenant AND o.customer_lead_id = p_customer AND o.document_kind = 'opening'
    ) x
    WHERE  x.outstanding_paise >= 1
    AND    x.credit - (x.running - x.outstanding_paise) > 0
$fn$;

-- ---- payments against an opening receivable --------------------------------------------------------

ALTER TABLE orders.payments ADD COLUMN opening_receivable_id uuid NULL;
ALTER TABLE orders.payments ALTER COLUMN order_id DROP NOT NULL;
ALTER TABLE orders.payments ADD CONSTRAINT orders_payments_one_target_check
    CHECK (num_nonnulls(order_id, opening_receivable_id) = 1);
ALTER TABLE orders.payments ADD CONSTRAINT orders_payments_opening_check
    CHECK (opening_receivable_id IS NULL OR (cheque_id IS NULL AND kind IN ('full', 'refund')));
ALTER TABLE orders.payments ADD CONSTRAINT fk_orders_payments_opening
    FOREIGN KEY (tenant_id, opening_receivable_id) REFERENCES orders.opening_receivables (tenant_id, id);
CREATE INDEX idx_orders_payments_tenant_opening_received
    ON orders.payments (tenant_id, opening_receivable_id, received_at)
    WHERE opening_receivable_id IS NOT NULL;

COMMENT ON TABLE orders.opening_receivables IS
    'What a customer owed at the cut-over to LeadKart, from the old books: one open bill or the ledger difference. Posted once by an import, never changed or deleted; negative = an advance received. Counts in receivables like an invoice.';
COMMENT ON COLUMN orders.receivables.document_kind IS
    'invoice or opening, generated from which document id is set.';
COMMENT ON COLUMN orders.receivables.document_id IS
    'The invoice or the opening receivable the row is for, generated.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Final review I2: the Down refuses while the table holds rows (pre-launch rollback of an empty
-- schema only). is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.opening_receivables) THEN
        RAISE EXCEPTION 'migration 20261210040001 down: orders.opening_receivables holds rows; a rollback never destroys business records (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

DROP INDEX IF EXISTS orders.idx_orders_payments_tenant_opening_received;
DROP FUNCTION IF EXISTS orders.opening_cover(uuid, uuid);
ALTER TABLE orders.payments DROP CONSTRAINT IF EXISTS fk_orders_payments_opening;
ALTER TABLE orders.payments DROP CONSTRAINT IF EXISTS orders_payments_opening_check;
ALTER TABLE orders.payments DROP CONSTRAINT IF EXISTS orders_payments_one_target_check;
ALTER TABLE orders.payments ALTER COLUMN order_id SET NOT NULL;
ALTER TABLE orders.payments DROP COLUMN IF EXISTS opening_receivable_id;

DROP INDEX IF EXISTS orders.idx_orders_receivables_openings;
DROP INDEX IF EXISTS orders.idx_orders_receivables_tenant_credits;
DROP INDEX IF EXISTS orders.idx_orders_receivables_customer;
CREATE INDEX idx_orders_receivables_customer ON orders.receivables (customer_lead_id, tenant_id, invoice_id);
DROP INDEX IF EXISTS orders.idx_orders_receivables_tenant_open_due;
CREATE INDEX idx_orders_receivables_tenant_open_due
    ON orders.receivables (tenant_id, due_on, invoice_id)
    WHERE outstanding_paise >= 1;
ALTER TABLE orders.receivables DROP CONSTRAINT IF EXISTS fk_orders_receivables_opening;
ALTER TABLE orders.receivables DROP CONSTRAINT IF EXISTS receivables_billed_paise_check;
ALTER TABLE orders.receivables ADD CONSTRAINT receivables_billed_paise_check CHECK (billed_paise >= 0);
ALTER TABLE orders.receivables DROP CONSTRAINT IF EXISTS orders_receivables_author_check;
ALTER TABLE orders.receivables DROP CONSTRAINT IF EXISTS orders_receivables_opening_check;
ALTER TABLE orders.receivables DROP CONSTRAINT IF EXISTS orders_receivables_one_document_check;
ALTER TABLE orders.receivables DROP CONSTRAINT IF EXISTS uq_orders_receivables_invoice;
ALTER TABLE orders.receivables DROP CONSTRAINT IF EXISTS receivables_pkey;
ALTER TABLE orders.receivables
    ALTER COLUMN invoice_id SET NOT NULL,
    ALTER COLUMN order_id   SET NOT NULL,
    ALTER COLUMN created_by_membership_id SET NOT NULL;
ALTER TABLE orders.receivables ADD PRIMARY KEY (tenant_id, invoice_id);
ALTER TABLE orders.receivables
    DROP COLUMN IF EXISTS document_id,
    DROP COLUMN IF EXISTS document_kind,
    DROP COLUMN IF EXISTS operator_person_id,
    DROP COLUMN IF EXISTS opening_receivable_id;

DROP TABLE IF EXISTS orders.opening_receivables;

-- +goose StatementEnd
