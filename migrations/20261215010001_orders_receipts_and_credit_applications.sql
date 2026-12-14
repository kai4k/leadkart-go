-- Apply credit, customers (spec 2026-12-14-apply-credit-design, plan 2): customer money is a numbered receipt, with or
-- without bills, and any customer credit is set against any open invoice or opening bill by an application that is
-- audited and reversed, never rewritten or deleted (ADR 0071).
--
--   * orders.receipts: one row per receipt (RCT-0001, the company's series: document_number_sequences gains
--     `receipt`). on_account_paise is the money not yet set against a bill, stored and moved under the receipt's row
--     lock. A receipt may be earmarked to an order (its token): order_id + earmark none | held | applied | lifted; a
--     held receipt keeps its whole amount for the order's invoice. A receipt is never edited or deleted, only
--     cancelled (whole, with a reason and its author: the member, or the LeadKart operator's person inside the
--     company's operator scope, ADR 0080). SELECT, INSERT and UPDATE policies; 20261215010002 takes DELETE from the
--     application role.
--   * orders.credit_applications: plan 1's purchase.credit_applications with the orders kinds. Append-only: an
--     application's net effect is +amount, a reversal's -amount (reverses_id, unique: one per application). The source
--     (receipt, opening, invoice) and the target (invoice, opening) are polymorphic ids with no foreign key; the party
--     is the customer lead on both sides (no foreign key: ADR 0001). SELECT and INSERT policies; 20261215010002 takes
--     UPDATE and DELETE from the application role.
--   * orders.receivables gains applied_in_paise (credit set against the document) and applied_out_paise (the
--     document's own credit used); the adds-up CHECK widens to them. idx_orders_receivables_tenant_credits is rebuilt
--     over every receivable below zero (an opening credit or an overpaid invoice), the receivables arm of the credit
--     to apply.
--   * orders.customer_credit_to_apply_paise(tenant, customer): the customer's receipts on account (not cancelled, not
--     held) and its receivables' credit, each sum through its partial index.
--   * Hand payments on opening receivables retire (spec "Retired"): money for an opening bill is a receipt applied
--     to it. orders.payments.opening_receivable_id (its foreign key, CHECKs and index) is dropped and every payment
--     names an order again. Pre-launch: a database holding such a payment is recreated, never backfilled; the Up
--     refuses while one exists and changes nothing.

-- +goose Up
-- +goose StatementBegin

-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.payments WHERE opening_receivable_id IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261215010001 up: payments against opening receivables exist; a pre-launch database is recreated, never backfilled';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

-- ---- receipts ----------------------------------------------------------------------------------------

CREATE TABLE orders.receipts (
    id                       uuid        NOT NULL,
    tenant_id                uuid        NOT NULL,
    number_seq               bigint      NOT NULL CHECK (number_seq > 0),
    -- the CRM lead who paid (a wire-stable id, not a foreign key: ADR 0001)
    customer_lead_id         uuid        NOT NULL,
    amount_paise             bigint      NOT NULL CHECK (amount_paise > 0),
    -- a cheque is logged in the cheque register and becomes a payment when it clears
    method                   text        NOT NULL CHECK (method IN ('upi', 'neft', 'rtgs', 'imps', 'cash', 'card_offline')),
    reference                text        NOT NULL DEFAULT '' CHECK (length(reference) <= 100),
    received_on              date        NOT NULL,
    notes                    text        NOT NULL DEFAULT '' CHECK (length(notes) <= 2000),
    -- the money not yet set against a bill
    on_account_paise         bigint      NOT NULL,
    -- the order the receipt is earmarked to (its token), or NULL
    order_id                 uuid        NULL,
    earmark                  text        NOT NULL DEFAULT 'none' CHECK (earmark IN ('none', 'held', 'applied', 'lifted')),
    version                  bigint      NOT NULL DEFAULT 0,
    created_at               timestamptz NOT NULL,
    created_by_membership_id uuid        NOT NULL,
    cancelled_at             timestamptz NULL,
    cancel_reason            text        NOT NULL DEFAULT '' CHECK (length(cancel_reason) <= 500),
    -- who cancelled it: the member, or the LeadKart operator's person inside the company's operator scope (ADR 0080),
    -- exactly one once cancelled, neither while it stands
    cancelled_by_membership_id      uuid NULL,
    cancelled_by_operator_person_id uuid NULL,

    PRIMARY KEY (tenant_id, id),
    CONSTRAINT uq_orders_receipts_number UNIQUE (tenant_id, number_seq),
    CONSTRAINT orders_receipts_on_account_check CHECK (on_account_paise BETWEEN 0 AND amount_paise),
    CONSTRAINT orders_receipts_earmark_order_check CHECK ((order_id IS NULL) = (earmark = 'none')),
    CONSTRAINT orders_receipts_held_whole_check CHECK (earmark <> 'held' OR on_account_paise = amount_paise),
    CONSTRAINT orders_receipts_cancelled_check
        CHECK (num_nonnulls(cancelled_by_membership_id, cancelled_by_operator_person_id) = CASE WHEN cancelled_at IS NULL THEN 0 ELSE 1 END
               AND (cancelled_at IS NULL) = (cancel_reason = '')),
    CONSTRAINT orders_receipts_cancelled_whole_check CHECK (cancelled_at IS NULL OR on_account_paise = amount_paise),
    CONSTRAINT fk_orders_receipts_order FOREIGN KEY (tenant_id, order_id) REFERENCES orders.orders (tenant_id, id)
);

-- a non-empty reference (bank UTR, UPI ref) is the company's once: a retried entry is refused
CREATE UNIQUE INDEX uq_orders_receipts_reference ON orders.receipts (tenant_id, reference) WHERE reference <> '';
-- the company's receipts and one customer's, newest first
CREATE INDEX idx_orders_receipts_tenant_created   ON orders.receipts (tenant_id, created_at DESC, id DESC);
CREATE INDEX idx_orders_receipts_customer_created ON orders.receipts (tenant_id, customer_lead_id, created_at DESC, id DESC);
-- a customer's money on account: the receipts arm of orders.customer_credit_to_apply_paise
CREATE INDEX idx_orders_receipts_customer_on_account ON orders.receipts (tenant_id, customer_lead_id) INCLUDE (on_account_paise)
    WHERE on_account_paise > 0 AND cancelled_at IS NULL AND earmark <> 'held';
-- an order's earmarked receipts, newest first; and the ones it still holds (its token, applied at its invoice)
CREATE INDEX idx_orders_receipts_order      ON orders.receipts (tenant_id, order_id, created_at DESC, id DESC) WHERE order_id IS NOT NULL;
CREATE INDEX idx_orders_receipts_order_held ON orders.receipts (tenant_id, order_id) WHERE earmark = 'held' AND cancelled_at IS NULL;
-- the Home's collections by the day received
CREATE INDEX idx_orders_receipts_tenant_received ON orders.receipts (tenant_id, received_on, id) WHERE cancelled_at IS NULL;

ALTER TABLE orders.receipts ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.receipts FORCE  ROW LEVEL SECURITY;

-- cancelled, never deleted: no DELETE policy
CREATE POLICY orders_receipts_select ON orders.receipts
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_receipts_insert ON orders.receipts
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_receipts_update ON orders.receipts
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.receipts IS
    'Customer money received (RCT-0001), with or without bills. on_account_paise is what is not yet set against a bill; an earmark holds it for an order''s invoice (its token). Cancelled whole, never edited or deleted.';

ALTER TABLE orders.document_number_sequences DROP CONSTRAINT document_number_sequences_kind_check;
ALTER TABLE orders.document_number_sequences
    ADD CONSTRAINT document_number_sequences_kind_check CHECK (kind IN ('quotation', 'sales_order', 'write_off', 'deposit_slip', 'receipt'));

-- ---- credit applications -------------------------------------------------------------------------------

CREATE TABLE orders.credit_applications (
    id                       uuid        NOT NULL,
    tenant_id                uuid        NOT NULL,
    -- the customer lead on both sides (a wire-stable id, not a foreign key: ADR 0001)
    party_id                 uuid        NOT NULL,
    source_kind              varchar(16) NOT NULL CHECK (source_kind IN ('receipt', 'opening', 'invoice')),
    source_id                uuid        NOT NULL,
    target_kind              varchar(16) NOT NULL CHECK (target_kind IN ('invoice', 'opening')),
    target_id                uuid        NOT NULL,
    amount_paise             bigint      NOT NULL CHECK (amount_paise > 0),
    -- the application this row undoes; NULL for an application
    reverses_id              uuid        NULL,
    reason                   text        NOT NULL DEFAULT '' CHECK (length(reason) <= 500),
    applied_on               date        NOT NULL,
    created_at               timestamptz NOT NULL,
    -- the member who wrote it, or the LeadKart operator's person inside the company's operator scope (ADR 0080)
    created_by_membership_id uuid        NULL,
    operator_person_id       uuid        NULL,

    PRIMARY KEY (tenant_id, id),
    CONSTRAINT orders_credit_applications_author_check CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1),
    CONSTRAINT orders_credit_applications_distinct_check CHECK (source_id <> target_id),
    CONSTRAINT orders_credit_applications_reversal_reason_check CHECK ((reverses_id IS NULL) = (reason = '')),
    CONSTRAINT uq_orders_credit_applications_reverses UNIQUE (tenant_id, reverses_id),
    CONSTRAINT fk_orders_credit_applications_reverses FOREIGN KEY (tenant_id, reverses_id)
        REFERENCES orders.credit_applications (tenant_id, id)
);

CREATE INDEX idx_orders_credit_apps_party  ON orders.credit_applications (tenant_id, party_id, created_at DESC, id DESC);
CREATE INDEX idx_orders_credit_apps_source ON orders.credit_applications (tenant_id, source_id, created_at DESC, id DESC);
CREATE INDEX idx_orders_credit_apps_target ON orders.credit_applications (tenant_id, target_id, created_at DESC, id DESC);

ALTER TABLE orders.credit_applications ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.credit_applications FORCE  ROW LEVEL SECURITY;

CREATE POLICY orders_credit_applications_select ON orders.credit_applications
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_credit_applications_insert ON orders.credit_applications
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.credit_applications IS
    'Customer credit set against what is owed, one row per application or reversal. Append-only: net effect +amount, a reversal -amount (reverses_id, unique). Never rewritten or deleted.';

-- ---- the receivables projection: what applications moved ------------------------------------------------

ALTER TABLE orders.receivables
    ADD COLUMN applied_in_paise  bigint NOT NULL DEFAULT 0 CONSTRAINT orders_receivables_applied_in_check  CHECK (applied_in_paise >= 0),
    ADD COLUMN applied_out_paise bigint NOT NULL DEFAULT 0 CONSTRAINT orders_receivables_applied_out_check CHECK (applied_out_paise >= 0),
    DROP CONSTRAINT orders_receivables_adds_up_check,
    ADD CONSTRAINT orders_receivables_adds_up_check
        CHECK (outstanding_paise = billed_paise - received_paise - credited_paise - written_off_paise + charges_paise
                                   - applied_in_paise + applied_out_paise);

COMMENT ON COLUMN orders.receivables.applied_in_paise IS
    'Customer credit set against this document: its net applications as the target.';
COMMENT ON COLUMN orders.receivables.applied_out_paise IS
    'This document''s own credit used (an opening credit or an overpaid invoice): its net applications as the source.';

-- every receivable below zero is a credit (an opening credit, an overpaid invoice); the old predicate
-- (billed_paise < 0 AND outstanding_paise < 0) implies this one, so its readers keep the index
DROP INDEX orders.idx_orders_receivables_tenant_credits;
CREATE INDEX idx_orders_receivables_tenant_credits
    ON orders.receivables (tenant_id, customer_lead_id) INCLUDE (outstanding_paise)
    WHERE outstanding_paise < 0;

-- ---- payments pay an order only --------------------------------------------------------------------------

DROP INDEX orders.idx_orders_payments_tenant_opening_received;
ALTER TABLE orders.payments
    DROP CONSTRAINT fk_orders_payments_opening,
    DROP CONSTRAINT orders_payments_opening_check,
    DROP CONSTRAINT orders_payments_one_target_check,
    DROP COLUMN opening_receivable_id,
    ALTER COLUMN order_id SET NOT NULL;

-- ---- what stands to one customer's credit ----------------------------------------------------------------
-- Each sum spells its partial index's predicate: the receipts' money on account (not cancelled, not held for an
-- order), the receivables below zero. SECURITY INVOKER: the tables' row-level security applies.

CREATE FUNCTION orders.customer_credit_to_apply_paise(p_tenant uuid, p_customer uuid)
RETURNS bigint LANGUAGE sql STABLE PARALLEL SAFE SECURITY INVOKER AS $fn$
    SELECT (coalesce((SELECT sum(r.on_account_paise) FROM orders.receipts r
                      WHERE r.tenant_id = p_tenant AND r.customer_lead_id = p_customer
                      AND r.on_account_paise > 0 AND r.cancelled_at IS NULL AND r.earmark <> 'held'), 0)
            + coalesce((SELECT -sum(v.outstanding_paise) FROM orders.receivables v
                      WHERE v.tenant_id = p_tenant AND v.customer_lead_id = p_customer AND v.outstanding_paise < 0), 0))::bigint
$fn$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while a receipt or an application exists.
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.receipts) OR EXISTS (SELECT 1 FROM orders.credit_applications) THEN
        RAISE EXCEPTION 'migration 20261215010001 down: receipts or credit applications exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

DROP FUNCTION IF EXISTS orders.customer_credit_to_apply_paise(uuid, uuid);

ALTER TABLE orders.payments
    ALTER COLUMN order_id DROP NOT NULL,
    ADD COLUMN opening_receivable_id uuid NULL,
    ADD CONSTRAINT orders_payments_one_target_check CHECK (num_nonnulls(order_id, opening_receivable_id) = 1),
    ADD CONSTRAINT orders_payments_opening_check
        CHECK (opening_receivable_id IS NULL OR (cheque_id IS NULL AND kind IN ('full', 'refund'))),
    ADD CONSTRAINT fk_orders_payments_opening
        FOREIGN KEY (tenant_id, opening_receivable_id) REFERENCES orders.opening_receivables (tenant_id, id);
CREATE INDEX idx_orders_payments_tenant_opening_received
    ON orders.payments (tenant_id, opening_receivable_id, received_at)
    WHERE opening_receivable_id IS NOT NULL;

DROP INDEX IF EXISTS orders.idx_orders_receivables_tenant_credits;
CREATE INDEX idx_orders_receivables_tenant_credits
    ON orders.receivables (tenant_id, customer_lead_id)
    WHERE billed_paise < 0 AND outstanding_paise < 0;

ALTER TABLE orders.receivables
    DROP CONSTRAINT orders_receivables_adds_up_check,
    DROP COLUMN applied_out_paise,
    DROP COLUMN applied_in_paise,
    ADD CONSTRAINT orders_receivables_adds_up_check
        CHECK (outstanding_paise = billed_paise - received_paise - credited_paise - written_off_paise + charges_paise);

DROP TABLE IF EXISTS orders.credit_applications;

-- Back to the kinds the previous migrations left. NOT VALID: a sequence row written under the wider list stays as it
-- is (nothing is deleted); new rows meet the narrower list.
ALTER TABLE orders.document_number_sequences DROP CONSTRAINT document_number_sequences_kind_check;
ALTER TABLE orders.document_number_sequences
    ADD CONSTRAINT document_number_sequences_kind_check CHECK (kind IN ('quotation', 'sales_order', 'write_off', 'deposit_slip')) NOT VALID;

DROP TABLE IF EXISTS orders.receipts;
-- +goose StatementEnd
