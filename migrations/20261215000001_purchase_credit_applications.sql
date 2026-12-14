-- Apply credit (spec 2026-12-14-apply-credit-design): a supplier's credit set against what the company owes it,
-- recorded bill by bill, undone by a reversal row, never rewritten or deleted (ADR 0071).
--
--   * purchase.credit_applications: append-only. An application's net effect is +amount, a reversal's -amount
--     (a reversal names reverses_id, unique: one per application, carries a reason, is never reversed itself).
--     SELECT and INSERT policies only; 20261215000002 takes UPDATE and DELETE from the application role.
--     The source (payment, opening payable, debit note) and the target (bill, opening payable) are polymorphic
--     ids with no foreign key; the party is the supplier on both sides.
--   * The stored settlement: a payment's cancellation (its number stays, its money no longer counts), a debit
--     note's credit not yet applied (unapplied_paise), an opening payable's applied_paise. Each moves under
--     its row's lock in the transaction of the write; purchase.supplier_on_account_paise reads them through
--     partial indexes.
--   * supplier_payments.allocations is dropped (pre-launch: no backfill, no compat shim).
--   * purchase.guard_opening_payable_update lets applied_paise move with the settlement.

-- +goose Up
-- +goose StatementBegin

SET LOCAL lock_timeout = '5s';

CREATE TABLE purchase.credit_applications (
    id                       uuid        NOT NULL,
    tenant_id                uuid        NOT NULL,
    party_id                 uuid        NOT NULL REFERENCES purchase.suppliers (id),
    source_kind              varchar(16) NOT NULL CHECK (source_kind IN ('payment', 'opening', 'debit_note')),
    source_id                uuid        NOT NULL,
    target_kind              varchar(16) NOT NULL CHECK (target_kind IN ('bill', 'opening')),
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
    CONSTRAINT purchase_credit_applications_author_check CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1),
    CONSTRAINT purchase_credit_applications_distinct_check CHECK (source_id <> target_id),
    CONSTRAINT purchase_credit_applications_reversal_reason_check CHECK ((reverses_id IS NULL) = (reason = '')),
    CONSTRAINT uq_purchase_credit_applications_reverses UNIQUE (tenant_id, reverses_id),
    CONSTRAINT fk_purchase_credit_applications_reverses FOREIGN KEY (tenant_id, reverses_id)
        REFERENCES purchase.credit_applications (tenant_id, id)
);

CREATE INDEX idx_purchase_credit_apps_party  ON purchase.credit_applications (tenant_id, party_id, created_at DESC, id DESC);
CREATE INDEX idx_purchase_credit_apps_source ON purchase.credit_applications (tenant_id, source_id, created_at DESC, id DESC);
CREATE INDEX idx_purchase_credit_apps_target ON purchase.credit_applications (tenant_id, target_id, created_at DESC, id DESC);

ALTER TABLE purchase.credit_applications ENABLE ROW LEVEL SECURITY;
ALTER TABLE purchase.credit_applications FORCE  ROW LEVEL SECURITY;

CREATE POLICY credit_applications_select ON purchase.credit_applications
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY credit_applications_insert ON purchase.credit_applications
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE purchase.credit_applications IS
    'Supplier credit set against what is owed, one row per application or reversal. Append-only: net effect +amount, a reversal -amount (reverses_id, unique). Never rewritten or deleted.';

-- ---- supplier payments: cancellation, no allocations ----------------------------------------------

ALTER TABLE purchase.supplier_payments
    DROP COLUMN allocations,
    ADD COLUMN cancelled_at              timestamptz NULL,
    ADD COLUMN cancel_reason             text        NOT NULL DEFAULT '' CHECK (length(cancel_reason) <= 500),
    -- who cancelled it: the member, or the LeadKart operator's person inside the company's operator scope (ADR 0080),
    -- exactly one once cancelled, neither while it stands
    ADD COLUMN cancelled_by_membership_id      uuid NULL,
    ADD COLUMN cancelled_by_operator_person_id uuid NULL,
    ADD CONSTRAINT purchase_supplier_payments_cancelled_check
        CHECK (num_nonnulls(cancelled_by_membership_id, cancelled_by_operator_person_id) = CASE WHEN cancelled_at IS NULL THEN 0 ELSE 1 END
               AND (cancelled_at IS NULL) = (cancel_reason = '')),
    ADD CONSTRAINT purchase_supplier_payments_cancelled_whole_check
        CHECK (cancelled_at IS NULL OR on_account_paise = amount_paise);

CREATE INDEX idx_purchase_payments_supplier_on_account
    ON purchase.supplier_payments (tenant_id, supplier_id) INCLUDE (on_account_paise)
    WHERE on_account_paise > 0 AND cancelled_at IS NULL;

-- ---- debit notes: the credit not yet applied -------------------------------------------------------

ALTER TABLE purchase.debit_notes
    ADD COLUMN unapplied_paise bigint NOT NULL DEFAULT 0 CONSTRAINT purchase_debit_notes_unapplied_range_check CHECK (unapplied_paise >= 0 AND unapplied_paise <= amount_paise),
    ADD CONSTRAINT purchase_debit_notes_unapplied_check CHECK (unapplied_paise = 0 OR (bill_id IS NULL AND status = 'issued'));

CREATE INDEX idx_purchase_dn_supplier_unapplied
    ON purchase.debit_notes (tenant_id, supplier_id) INCLUDE (unapplied_paise)
    WHERE unapplied_paise > 0;

-- ---- opening payables: the credit applied ----------------------------------------------------------

ALTER TABLE purchase.opening_payables
    ADD COLUMN applied_paise bigint NOT NULL DEFAULT 0 CHECK (applied_paise >= 0),
    DROP CONSTRAINT purchase_opening_payables_adds_up_check,
    ADD CONSTRAINT purchase_opening_payables_adds_up_check CHECK (outstanding_paise = open_paise - paid_paise + applied_paise),
    ADD CONSTRAINT purchase_opening_payables_applied_check CHECK (applied_paise = 0 OR (open_paise < 0 AND outstanding_paise <= 0));

CREATE INDEX idx_purchase_opening_payables_supplier_credit
    ON purchase.opening_payables (tenant_id, supplier_id) INCLUDE (outstanding_paise)
    WHERE outstanding_paise < 0;

CREATE OR REPLACE FUNCTION purchase.guard_opening_payable_update() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF NEW.number IS DISTINCT FROM OLD.number
       AND (OLD.kind <> 'bill' OR OLD.number <> '' OR NEW.number = '') THEN
        RAISE EXCEPTION 'an opening payable''s number is imported history: only a bill''s missing number is filled'
            USING ERRCODE = '23514', CONSTRAINT = 'opening_payables_number_fill_only';
    END IF;
    IF (to_jsonb(NEW) - ARRAY['number', 'paid_paise', 'applied_paise', 'outstanding_paise', 'version', 'updated_at'])
       IS DISTINCT FROM (to_jsonb(OLD) - ARRAY['number', 'paid_paise', 'applied_paise', 'outstanding_paise', 'version', 'updated_at']) THEN
        RAISE EXCEPTION 'an opening payable''s imported values are written once'
            USING ERRCODE = '23514', CONSTRAINT = 'opening_payables_imported_once';
    END IF;
    RETURN NEW;
END;
$$;

-- ---- what stands to the company's credit with one supplier -----------------------------------------
-- Same signature as 20261214210004. Each sum reads its partial index: the payments' advances not cancelled,
-- the opening payables below zero, the issued bill-less notes' unapplied credit.

CREATE OR REPLACE FUNCTION purchase.supplier_on_account_paise(p_tenant uuid, p_supplier uuid)
RETURNS bigint LANGUAGE sql STABLE PARALLEL SAFE AS $fn$
    SELECT (coalesce((SELECT sum(p.on_account_paise) FROM purchase.supplier_payments p
                      WHERE p.tenant_id = p_tenant AND p.supplier_id = p_supplier
                      AND p.cancelled_at IS NULL AND p.on_account_paise > 0), 0)
            + coalesce((SELECT -sum(o.outstanding_paise) FROM purchase.opening_payables o
                      WHERE o.tenant_id = p_tenant AND o.supplier_id = p_supplier AND o.outstanding_paise < 0), 0)
            + coalesce((SELECT sum(d.unapplied_paise) FROM purchase.debit_notes d
                      WHERE d.tenant_id = p_tenant AND d.supplier_id = p_supplier AND d.unapplied_paise > 0), 0))::bigint
$fn$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while an application or a cancelled
-- payment exists. is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM purchase.credit_applications)
       OR EXISTS (SELECT 1 FROM purchase.supplier_payments WHERE cancelled_at IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261215000001 down: credit applications or cancelled payments exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

CREATE OR REPLACE FUNCTION purchase.supplier_on_account_paise(p_tenant uuid, p_supplier uuid)
RETURNS bigint LANGUAGE sql STABLE PARALLEL SAFE AS $fn$
    SELECT (coalesce((SELECT sum(p.on_account_paise) FROM purchase.supplier_payments p
                      WHERE p.tenant_id = p_tenant AND p.supplier_id = p_supplier), 0)
            + coalesce((SELECT -sum(o.outstanding_paise) FROM purchase.opening_payables o
                      WHERE o.tenant_id = p_tenant AND o.supplier_id = p_supplier AND o.outstanding_paise < 0), 0)
            + coalesce((SELECT sum(d.amount_paise) FROM purchase.debit_notes d
                      WHERE d.tenant_id = p_tenant AND d.supplier_id = p_supplier AND d.bill_id IS NULL AND d.status = 'issued'), 0))::bigint
$fn$;

CREATE OR REPLACE FUNCTION purchase.guard_opening_payable_update() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF NEW.number IS DISTINCT FROM OLD.number
       AND (OLD.kind <> 'bill' OR OLD.number <> '' OR NEW.number = '') THEN
        RAISE EXCEPTION 'an opening payable''s number is imported history: only a bill''s missing number is filled'
            USING ERRCODE = '23514', CONSTRAINT = 'opening_payables_number_fill_only';
    END IF;
    IF (to_jsonb(NEW) - ARRAY['number', 'paid_paise', 'outstanding_paise', 'version', 'updated_at'])
       IS DISTINCT FROM (to_jsonb(OLD) - ARRAY['number', 'paid_paise', 'outstanding_paise', 'version', 'updated_at']) THEN
        RAISE EXCEPTION 'an opening payable''s imported values are written once'
            USING ERRCODE = '23514', CONSTRAINT = 'opening_payables_imported_once';
    END IF;
    RETURN NEW;
END;
$$;

DROP INDEX IF EXISTS purchase.idx_purchase_opening_payables_supplier_credit;
ALTER TABLE purchase.opening_payables
    DROP CONSTRAINT purchase_opening_payables_applied_check,
    DROP CONSTRAINT purchase_opening_payables_adds_up_check,
    DROP COLUMN applied_paise,
    ADD CONSTRAINT purchase_opening_payables_adds_up_check CHECK (outstanding_paise = open_paise - paid_paise);

DROP INDEX IF EXISTS purchase.idx_purchase_dn_supplier_unapplied;
ALTER TABLE purchase.debit_notes
    DROP CONSTRAINT purchase_debit_notes_unapplied_check,
    DROP COLUMN unapplied_paise;

DROP INDEX IF EXISTS purchase.idx_purchase_payments_supplier_on_account;
ALTER TABLE purchase.supplier_payments
    DROP CONSTRAINT purchase_supplier_payments_cancelled_whole_check,
    DROP CONSTRAINT purchase_supplier_payments_cancelled_check,
    DROP COLUMN cancelled_by_operator_person_id,
    DROP COLUMN cancelled_by_membership_id,
    DROP COLUMN cancel_reason,
    DROP COLUMN cancelled_at,
    ADD COLUMN allocations jsonb NOT NULL DEFAULT '[]';

DROP TABLE IF EXISTS purchase.credit_applications;
-- +goose StatementEnd
