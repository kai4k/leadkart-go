-- A wrong entry is cancelled, not edited or deleted: the row stays (ADR 0071). Checks and unique
-- indexes are dropped only to be re-added so that cancelled rows stop counting.
-- An opening payable typed wrong is cancelled, not edited: the row stays as history with a reason and counts
-- for nothing, and its natural key is free for the corrected entry. Only while no money has touched it.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.opening_payables
    ADD COLUMN cancelled_at timestamptz NULL,
    ADD COLUMN cancel_reason text NULL CONSTRAINT purchase_opening_payables_cancel_reason_check CHECK (char_length(cancel_reason) BETWEEN 1 AND 500),
    ADD COLUMN cancelled_by_membership_id uuid NULL,
    ADD COLUMN cancel_operator_person_id uuid NULL,
    DROP CONSTRAINT purchase_opening_payables_adds_up_check,
    ADD CONSTRAINT purchase_opening_payables_adds_up_check
        CHECK (outstanding_paise = CASE WHEN cancelled_at IS NULL THEN open_paise - paid_paise + applied_paise ELSE 0 END),
    ADD CONSTRAINT purchase_opening_payables_cancelled_whole_check
        CHECK (CASE WHEN cancelled_at IS NULL
                    THEN num_nonnulls(cancel_reason, cancelled_by_membership_id, cancel_operator_person_id) = 0
                    ELSE paid_paise = 0 AND applied_paise = 0 AND cancel_reason IS NOT NULL
                         AND num_nonnulls(cancelled_by_membership_id, cancel_operator_person_id) = 1
               END);

DROP INDEX purchase.uq_purchase_opening_payables_bill;
CREATE UNIQUE INDEX uq_purchase_opening_payables_bill
    ON purchase.opening_payables (tenant_id, supplier_id, number, bill_date)
    WHERE kind = 'bill' AND number <> '' AND cancelled_at IS NULL;
DROP INDEX purchase.uq_purchase_opening_payables_on_account;
CREATE UNIQUE INDEX uq_purchase_opening_payables_on_account
    ON purchase.opening_payables (tenant_id, supplier_id, number, bill_date)
    WHERE kind = 'on_account' AND number <> '' AND cancelled_at IS NULL;
DROP INDEX purchase.uq_purchase_opening_payables_difference;
CREATE UNIQUE INDEX uq_purchase_opening_payables_difference
    ON purchase.opening_payables (tenant_id, supplier_id)
    WHERE kind = 'difference' AND cancelled_at IS NULL;
DROP INDEX purchase.uq_purchase_opening_payables_source_key;
CREATE UNIQUE INDEX uq_purchase_opening_payables_source_key
    ON purchase.opening_payables (tenant_id, source_key)
    WHERE source_key IS NOT NULL AND cancelled_at IS NULL;
-- the statement's seek must not read past cancelled rows
DROP INDEX purchase.idx_purchase_opening_payables_supplier;
CREATE INDEX idx_purchase_opening_payables_supplier
    ON purchase.opening_payables (tenant_id, supplier_id, created_at DESC, id DESC)
    WHERE cancelled_at IS NULL;

CREATE OR REPLACE FUNCTION purchase.guard_opening_payable_update() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF OLD.cancelled_at IS NOT NULL THEN
        RAISE EXCEPTION 'a cancelled opening payable is history'
            USING ERRCODE = '23514', CONSTRAINT = 'opening_payables_cancelled_final';
    END IF;
    IF NEW.number IS DISTINCT FROM OLD.number
       AND (OLD.kind <> 'bill' OR OLD.number <> '' OR NEW.number = '') THEN
        RAISE EXCEPTION 'an opening payable''s number is imported history: only a bill''s missing number is filled'
            USING ERRCODE = '23514', CONSTRAINT = 'opening_payables_number_fill_only';
    END IF;
    IF (to_jsonb(NEW) - ARRAY['number', 'paid_paise', 'applied_paise', 'outstanding_paise', 'version', 'updated_at',
                              'cancelled_at', 'cancel_reason', 'cancelled_by_membership_id', 'cancel_operator_person_id'])
       IS DISTINCT FROM (to_jsonb(OLD) - ARRAY['number', 'paid_paise', 'applied_paise', 'outstanding_paise', 'version', 'updated_at',
                              'cancelled_at', 'cancel_reason', 'cancelled_by_membership_id', 'cancel_operator_person_id']) THEN
        RAISE EXCEPTION 'an opening payable''s imported values are written once'
            USING ERRCODE = '23514', CONSTRAINT = 'opening_payables_imported_once';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM purchase.opening_payables WHERE cancelled_at IS NOT NULL) THEN
        RAISE EXCEPTION 'cancelled opening payables exist: rolling back would count them again';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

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

DROP INDEX purchase.uq_purchase_opening_payables_bill;
CREATE UNIQUE INDEX uq_purchase_opening_payables_bill
    ON purchase.opening_payables (tenant_id, supplier_id, number, bill_date)
    WHERE kind = 'bill' AND number <> '';
DROP INDEX purchase.uq_purchase_opening_payables_on_account;
CREATE UNIQUE INDEX uq_purchase_opening_payables_on_account
    ON purchase.opening_payables (tenant_id, supplier_id, number, bill_date)
    WHERE kind = 'on_account' AND number <> '';
DROP INDEX purchase.uq_purchase_opening_payables_difference;
CREATE UNIQUE INDEX uq_purchase_opening_payables_difference
    ON purchase.opening_payables (tenant_id, supplier_id)
    WHERE kind = 'difference';
DROP INDEX purchase.uq_purchase_opening_payables_source_key;
CREATE UNIQUE INDEX uq_purchase_opening_payables_source_key
    ON purchase.opening_payables (tenant_id, source_key)
    WHERE source_key IS NOT NULL;
DROP INDEX purchase.idx_purchase_opening_payables_supplier;
CREATE INDEX idx_purchase_opening_payables_supplier
    ON purchase.opening_payables (tenant_id, supplier_id, created_at DESC, id DESC);

ALTER TABLE purchase.opening_payables
    DROP CONSTRAINT purchase_opening_payables_cancelled_whole_check,
    DROP CONSTRAINT purchase_opening_payables_adds_up_check,
    ADD CONSTRAINT purchase_opening_payables_adds_up_check CHECK (outstanding_paise = open_paise - paid_paise + applied_paise),
    DROP COLUMN cancelled_at,
    DROP COLUMN cancel_reason,
    DROP COLUMN cancelled_by_membership_id,
    DROP COLUMN cancel_operator_person_id;
-- +goose StatementEnd
