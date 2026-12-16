-- Apply credit, customers (spec 2026-12-14-apply-credit-design, plan 2): customer money is a numbered receipt, with or
-- without bills, and any customer credit is set against any open invoice or opening bill by an application that is
-- audited and reversed, never rewritten or deleted (ADR 0071).
--
--   * orders.receipts: one row per receipt (RCT-0001, the company's series: document_number_sequences gains
--     `receipt`, and `refund` for the advance refunds). on_account_paise is the money not yet set against a bill,
--     refunded_paise the money paid back, both stored and moved under the receipt's row lock. A receipt may be
--     earmarked to an order (its token, the token saga): order_id + earmark none | pending | held | applied | released;
--     a pending or held receipt keeps its whole amount for the order, a released one says why (earmark_reason). A
--     receipt by order_transfer is money moved from another order (from_order_id, ruling Q3), never a token. A receipt
--     is never edited or deleted, only cancelled (whole and unrefunded, with a reason and its author: the member, or the
--     LeadKart operator's person inside the company's operator scope, ADR 0080). SELECT, INSERT and UPDATE policies;
--     20261215010002 takes DELETE from the application role.
--   * orders.credit_applications: plan 1's purchase.credit_applications with the orders kinds. Append-only: an
--     application's net effect is +amount, a reversal's -amount (reverses_id, unique: one per application). The source
--     (receipt, opening, invoice) and the target (invoice, opening) are polymorphic ids with no foreign key; the party
--     is the customer lead on both sides (no foreign key: ADR 0001). SELECT and INSERT policies; 20261215010002 takes
--     UPDATE and DELETE from the application role.
--   * orders.advance_refunds: money on account paid back to the customer (RFD-0001), from one receipt, maybe at an
--     order's cancel; a wrong one is reversed by an unnumbered row with a reason (ruling Q6), once. Append-only.
--   * orders.order_cancel_settlements: the money side of an order's cancel (ADR 0086 §2), one row per order: none,
--     keep as advance or refund, with what was kept and refunded, or failed with why (moving nothing). Append-only.
--     Both take SELECT and INSERT policies; 20261215010002 takes UPDATE and DELETE from the application role.
--   * orders.receivables gains applied_in_paise (credit set against the document) and applied_out_paise (the
--     document's own credit used); the adds-up CHECK widens to them. idx_orders_receivables_tenant_credits is rebuilt
--     over every receivable below zero (an opening credit or an overpaid invoice), the receivables arm of the credit
--     to apply.
--   * orders.customer_credit_to_apply_paise(tenant, customer): the customer's receipts on account (not cancelled, not
--     pending or held for an order) and its receivables' credit, each sum through its partial index.
--   * Hand payments on opening receivables retire (spec "Retired"): money for an opening bill is a receipt applied
--     to it. orders.payments.opening_receivable_id (its foreign key, CHECKs and index) is dropped and every payment
--     names an order again; a payment of kind transfer_out by order_transfer moves an order's money to another order
--     (ruling Q3). Pre-launch: a database holding such a payment is recreated, never backfilled; the Up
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
    method                   text        NOT NULL CHECK (method IN ('upi', 'neft', 'rtgs', 'imps', 'cash', 'card_offline', 'order_transfer')),
    -- the order an order_transfer receipt's money came from (ruling Q3), or NULL
    from_order_id            uuid        NULL,
    reference                text        NOT NULL DEFAULT '' CHECK (length(reference) <= 100),
    received_on              date        NOT NULL,
    notes                    text        NOT NULL DEFAULT '' CHECK (length(notes) <= 2000),
    -- the money not yet set against a bill
    on_account_paise         bigint      NOT NULL,
    -- the money paid back to the customer (its advance refunds less their reversals)
    refunded_paise           bigint      NOT NULL DEFAULT 0,
    -- the order the receipt is earmarked to (its token), or NULL
    order_id                 uuid        NULL,
    earmark                  text        NOT NULL DEFAULT 'none' CHECK (earmark IN ('none', 'pending', 'held', 'applied', 'released')),
    -- why a released earmark let go of its order
    earmark_reason           text        NOT NULL DEFAULT ''
        CHECK (earmark_reason IN ('', 'order_cancelled', 'token_already_recorded', 'order_not_awaiting_token', 'receipt_cancelled')),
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
    CONSTRAINT orders_receipts_transfer_check
        CHECK ((from_order_id IS NOT NULL) = (method = 'order_transfer') AND (from_order_id IS NULL OR order_id IS NULL)),
    CONSTRAINT orders_receipts_on_account_check
        CHECK (on_account_paise >= 0 AND refunded_paise >= 0 AND on_account_paise + refunded_paise <= amount_paise),
    CONSTRAINT orders_receipts_earmark_order_check CHECK ((order_id IS NULL) = (earmark = 'none')),
    CONSTRAINT orders_receipts_earmark_reason_check CHECK ((earmark = 'released') = (earmark_reason <> '')),
    CONSTRAINT orders_receipts_earmarked_whole_check CHECK (earmark NOT IN ('pending', 'held') OR on_account_paise = amount_paise),
    CONSTRAINT orders_receipts_cancelled_check
        CHECK (num_nonnulls(cancelled_by_membership_id, cancelled_by_operator_person_id) = CASE WHEN cancelled_at IS NULL THEN 0 ELSE 1 END
               AND (cancelled_at IS NULL) = (cancel_reason = '')),
    CONSTRAINT orders_receipts_cancelled_whole_check
        CHECK (cancelled_at IS NULL OR (on_account_paise = amount_paise AND refunded_paise = 0)),
    -- a cancelled receipt keeps no order waiting: its earmark is released first
    CONSTRAINT orders_receipts_cancelled_earmark_check CHECK (cancelled_at IS NULL OR earmark NOT IN ('pending', 'held')),
    CONSTRAINT fk_orders_receipts_order FOREIGN KEY (tenant_id, order_id) REFERENCES orders.orders (tenant_id, id),
    CONSTRAINT fk_orders_receipts_from_order FOREIGN KEY (tenant_id, from_order_id) REFERENCES orders.orders (tenant_id, id)
);

-- a non-empty reference (bank UTR, UPI ref) is the company's once among its live receipts: a retried entry is refused, a
-- cancelled receipt frees its reference; a transfer's reference (the source order's number) may repeat
CREATE UNIQUE INDEX uq_orders_receipts_reference ON orders.receipts (tenant_id, reference)
    WHERE reference <> '' AND method <> 'order_transfer' AND cancelled_at IS NULL;
-- the company's receipts and one customer's, newest first
CREATE INDEX idx_orders_receipts_tenant_created   ON orders.receipts (tenant_id, created_at DESC, id DESC);
CREATE INDEX idx_orders_receipts_customer_created ON orders.receipts (tenant_id, customer_lead_id, created_at DESC, id DESC);
-- a customer's money on account: the receipts arm of orders.customer_credit_to_apply_paise
CREATE INDEX idx_orders_receipts_customer_on_account ON orders.receipts (tenant_id, customer_lead_id) INCLUDE (on_account_paise)
    WHERE on_account_paise > 0 AND cancelled_at IS NULL AND earmark NOT IN ('pending', 'held');
-- an order's earmarked receipts, newest first; and the ones it still keeps (its token, pending or held)
CREATE INDEX idx_orders_receipts_order ON orders.receipts (tenant_id, order_id, created_at DESC, id DESC) WHERE order_id IS NOT NULL;
CREATE INDEX idx_orders_receipts_order_earmarked ON orders.receipts (tenant_id, order_id) INCLUDE (amount_paise, earmark)
    WHERE earmark IN ('pending', 'held') AND cancelled_at IS NULL;
-- the Home's collections by the day received; one customer's receipts by the day received, newest first
CREATE INDEX idx_orders_receipts_tenant_received ON orders.receipts (tenant_id, received_on, created_at, id) WHERE cancelled_at IS NULL;
CREATE INDEX idx_orders_receipts_customer_received
    ON orders.receipts (tenant_id, customer_lead_id, received_on DESC, created_at DESC, id DESC) WHERE cancelled_at IS NULL;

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
    'Customer money received (RCT-0001), with or without bills. on_account_paise is what is not yet set against a bill, refunded_paise what was paid back; an earmark keeps it for an order (its token: pending, held, applied or released with a reason). order_transfer: money moved from another order. Cancelled whole, never edited or deleted.';

ALTER TABLE orders.document_number_sequences DROP CONSTRAINT document_number_sequences_kind_check;
ALTER TABLE orders.document_number_sequences
    ADD CONSTRAINT document_number_sequences_kind_check CHECK (kind IN ('quotation', 'sales_order', 'write_off', 'deposit_slip', 'receipt', 'refund'));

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
    CONSTRAINT orders_credit_applications_not_self_check CHECK (reverses_id <> id),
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

-- ---- advance refunds -----------------------------------------------------------------------------------------

CREATE TABLE orders.advance_refunds (
    id                       uuid        NOT NULL,
    tenant_id                uuid        NOT NULL,
    -- RFD-0001 in the company's refund series; NULL on a reversal
    number_seq               bigint      NULL,
    -- the CRM lead paid back (a wire-stable id, not a foreign key: ADR 0001)
    customer_lead_id         uuid        NOT NULL,
    -- the receipt whose money on account is paid back
    receipt_id               uuid        NOT NULL,
    -- the cancelled order whose choice made it, or NULL
    order_id                 uuid        NULL,
    amount_paise             bigint      NOT NULL CHECK (amount_paise > 0),
    method                   text        NOT NULL CHECK (method IN ('upi', 'neft', 'rtgs', 'imps', 'cash', 'card_offline', 'cheque')),
    reference                text        NOT NULL DEFAULT '' CHECK (length(reference) <= 100),
    -- the day the money was paid back; a reversal's own accounting date
    paid_on                  date        NOT NULL,
    notes                    text        NOT NULL DEFAULT '' CHECK (length(notes) <= 2000),
    -- the refund this row reverses; NULL for a refund
    reverses_id              uuid        NULL,
    reason                   text        NOT NULL DEFAULT '' CHECK (length(reason) <= 500),
    created_at               timestamptz NOT NULL,
    -- the member who wrote it, or the LeadKart operator's person inside the company's operator scope (ADR 0080)
    created_by_membership_id uuid        NULL,
    operator_person_id       uuid        NULL,

    PRIMARY KEY (tenant_id, id),
    CONSTRAINT uq_orders_advance_refunds_number UNIQUE (tenant_id, number_seq),
    CONSTRAINT uq_orders_advance_refunds_reverses UNIQUE (tenant_id, reverses_id),
    -- a refund is numbered and has no reason; a reversal is unnumbered and says why
    CONSTRAINT orders_advance_refunds_reversal_check
        CHECK ((reverses_id IS NULL) = (reason = '') AND (reverses_id IS NULL) = (number_seq IS NOT NULL)
               AND (number_seq IS NULL OR number_seq > 0)),
    CONSTRAINT orders_advance_refunds_not_self_check CHECK (reverses_id <> id),
    CONSTRAINT orders_advance_refunds_author_check CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1),
    CONSTRAINT fk_orders_advance_refunds_receipt FOREIGN KEY (tenant_id, receipt_id) REFERENCES orders.receipts (tenant_id, id),
    CONSTRAINT fk_orders_advance_refunds_order FOREIGN KEY (tenant_id, order_id) REFERENCES orders.orders (tenant_id, id),
    CONSTRAINT fk_orders_advance_refunds_reverses FOREIGN KEY (tenant_id, reverses_id)
        REFERENCES orders.advance_refunds (tenant_id, id)
);

-- a receipt's refunds, newest first; a cancelled order's refund
CREATE INDEX idx_orders_advance_refunds_receipt ON orders.advance_refunds (tenant_id, receipt_id, created_at DESC, id DESC);
CREATE INDEX idx_orders_advance_refunds_order   ON orders.advance_refunds (tenant_id, order_id) WHERE order_id IS NOT NULL;

ALTER TABLE orders.advance_refunds ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.advance_refunds FORCE  ROW LEVEL SECURITY;

CREATE POLICY orders_advance_refunds_select ON orders.advance_refunds
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_advance_refunds_insert ON orders.advance_refunds
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.advance_refunds IS
    'Money on account paid back to a customer (RFD-0001), from one receipt. Append-only: a wrong refund is reversed by an unnumbered row with a reason (reverses_id, unique). Never rewritten or deleted.';

-- ---- order cancel settlements ---------------------------------------------------------------------------------

CREATE TABLE orders.order_cancel_settlements (
    tenant_id                uuid        NOT NULL,
    order_id                 uuid        NOT NULL,
    -- what the cancel did with the order's money: nothing to settle, kept on the customer's account, or refunded
    money                    text        NOT NULL CHECK (money IN ('none', 'keep_as_advance', 'refund')),
    kept_paise               bigint      NOT NULL CHECK (kept_paise >= 0),
    refunded_paise           bigint      NOT NULL CHECK (refunded_paise >= 0),
    settled_at               timestamptz NOT NULL,
    -- a cancel whose money could not be settled as chosen is recorded failed, with why (F18)
    outcome                  text        NOT NULL DEFAULT 'settled' CHECK (outcome IN ('settled', 'failed')),
    failure_reason           text        NOT NULL DEFAULT ''
        CHECK (failure_reason IN ('', 'refund_dated_before_money', 'refund_exceeds_credit', 'refund_duplicate_reference')),
    -- the member who cancelled, or the LeadKart operator's person inside the company's operator scope (ADR 0080)
    created_by_membership_id uuid        NULL,
    operator_person_id       uuid        NULL,

    PRIMARY KEY (tenant_id, order_id),
    -- the choice decides which amount may be above zero: keep as advance refunds nothing, refund keeps nothing, none
    -- does neither
    CONSTRAINT orders_order_cancel_settlements_amounts_check
        CHECK ((money <> 'keep_as_advance' OR refunded_paise = 0)
               AND (money <> 'refund' OR kept_paise = 0)
               AND (money <> 'none' OR (kept_paise = 0 AND refunded_paise = 0))),
    -- a failed settlement says why and keeps and refunds nothing; a settled one gives no reason
    CONSTRAINT orders_order_cancel_settlements_outcome_check
        CHECK ((outcome = 'failed') = (failure_reason <> '') AND (outcome = 'settled' OR (kept_paise = 0 AND refunded_paise = 0))),
    CONSTRAINT orders_order_cancel_settlements_author_check CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1),
    CONSTRAINT fk_orders_order_cancel_settlements_order FOREIGN KEY (tenant_id, order_id) REFERENCES orders.orders (tenant_id, id)
);

ALTER TABLE orders.order_cancel_settlements ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.order_cancel_settlements FORCE  ROW LEVEL SECURITY;

CREATE POLICY orders_order_cancel_settlements_select ON orders.order_cancel_settlements
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_order_cancel_settlements_insert ON orders.order_cancel_settlements
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE orders.order_cancel_settlements IS
    'The money side of an order''s cancel (ADR 0086 §2), one row per order: none, keep_as_advance or refund, with what was kept and refunded; outcome failed (with failure_reason) when it could not be settled as chosen. Append-only.';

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
    ALTER COLUMN order_id SET NOT NULL,
    -- an order's money moved to another order (ruling Q3): a transfer_out by order_transfer, never on a cheque
    DROP CONSTRAINT payments_kind_check,
    ADD CONSTRAINT payments_kind_check CHECK (kind IN ('token', 'full', 'refund', 'cheque_return', 'transfer_out')),
    DROP CONSTRAINT payments_method_check,
    ADD CONSTRAINT payments_method_check
        CHECK (method IN ('upi', 'neft', 'rtgs', 'imps', 'cheque', 'cash', 'card_offline', 'order_transfer')),
    ADD CONSTRAINT orders_payments_transfer_check
        CHECK ((kind = 'transfer_out') = (method = 'order_transfer') AND (kind <> 'transfer_out' OR cheque_id IS NULL)),
    -- a transfer carries no external reference, so uq_orders_payments_external_reference (WHERE external_reference
    -- <> '') never sees one
    ADD CONSTRAINT orders_payments_transfer_reference_check CHECK (kind <> 'transfer_out' OR external_reference = '');

-- ---- what stands to one customer's credit ----------------------------------------------------------------
-- Each sum spells its partial index's predicate: the receipts' money on account (not cancelled, not pending or held
-- for an order), the receivables below zero. SECURITY INVOKER: the tables' row-level security applies.

CREATE FUNCTION orders.customer_credit_to_apply_paise(p_tenant uuid, p_customer uuid)
RETURNS bigint LANGUAGE sql STABLE PARALLEL SAFE SECURITY INVOKER AS $fn$
    SELECT (coalesce((SELECT sum(r.on_account_paise) FROM orders.receipts r
                      WHERE r.tenant_id = p_tenant AND r.customer_lead_id = p_customer
                      AND r.on_account_paise > 0 AND r.cancelled_at IS NULL AND r.earmark NOT IN ('pending', 'held')), 0)
            + coalesce((SELECT -sum(v.outstanding_paise) FROM orders.receivables v
                      WHERE v.tenant_id = p_tenant AND v.customer_lead_id = p_customer AND v.outstanding_paise < 0), 0))::bigint
$fn$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while a receipt, an application, an advance refund
-- or a cancel settlement exists.
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.receipts) OR EXISTS (SELECT 1 FROM orders.credit_applications)
       OR EXISTS (SELECT 1 FROM orders.advance_refunds) OR EXISTS (SELECT 1 FROM orders.order_cancel_settlements) THEN
        RAISE EXCEPTION 'migration 20261215010001 down: receipts, credit applications, advance refunds or cancel settlements exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

DROP FUNCTION IF EXISTS orders.customer_credit_to_apply_paise(uuid, uuid);

-- Back to the kinds and methods the previous migrations left. NOT VALID: a row written under the wider lists stays as
-- it is (nothing is deleted); new rows meet the narrower lists.
ALTER TABLE orders.payments
    DROP CONSTRAINT orders_payments_transfer_reference_check,
    DROP CONSTRAINT orders_payments_transfer_check,
    DROP CONSTRAINT payments_method_check,
    ADD CONSTRAINT payments_method_check CHECK (method IN ('upi', 'neft', 'rtgs', 'imps', 'cheque', 'cash', 'card_offline')) NOT VALID,
    DROP CONSTRAINT payments_kind_check,
    ADD CONSTRAINT payments_kind_check CHECK (kind IN ('token', 'full', 'refund', 'cheque_return')) NOT VALID;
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

DROP TABLE IF EXISTS orders.order_cancel_settlements;
DROP TABLE IF EXISTS orders.advance_refunds;
DROP TABLE IF EXISTS orders.credit_applications;

-- Back to the kinds the previous migrations left. NOT VALID: a sequence row written under the wider list stays as it
-- is (nothing is deleted); new rows meet the narrower list.
ALTER TABLE orders.document_number_sequences DROP CONSTRAINT document_number_sequences_kind_check;
ALTER TABLE orders.document_number_sequences
    ADD CONSTRAINT document_number_sequences_kind_check CHECK (kind IN ('quotation', 'sales_order', 'write_off', 'deposit_slip')) NOT VALID;

DROP TABLE IF EXISTS orders.receipts;
-- +goose StatementEnd
