-- A wrong entry is cancelled, not edited or deleted: the row stays (ADR 0071). Checks and unique
-- indexes are dropped only to be re-added so that cancelled rows stop counting.
-- An opening receivable typed wrong is cancelled, not edited: the row stays as history with a reason and counts
-- for nothing, and its natural key is free for the corrected entry. Only while no money has touched it (the
-- domain judges that under the customer's money lock).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.opening_receivables
    ADD COLUMN cancelled_at timestamptz NULL,
    ADD COLUMN cancel_reason text NULL CONSTRAINT orders_opening_receivables_cancel_reason_check CHECK (char_length(cancel_reason) BETWEEN 1 AND 500),
    ADD COLUMN cancelled_by_membership_id uuid NULL,
    ADD COLUMN cancel_operator_person_id uuid NULL,
    ADD CONSTRAINT orders_opening_receivables_cancelled_whole_check
        CHECK (CASE WHEN cancelled_at IS NULL
                    THEN num_nonnulls(cancel_reason, cancelled_by_membership_id, cancel_operator_person_id) = 0
                    ELSE cancel_reason IS NOT NULL AND num_nonnulls(cancelled_by_membership_id, cancel_operator_person_id) = 1
               END);

DROP INDEX orders.uq_orders_opening_receivables_bill;
CREATE UNIQUE INDEX uq_orders_opening_receivables_bill
    ON orders.opening_receivables (tenant_id, customer_lead_id, number, bill_date)
    WHERE kind = 'bill' AND number <> '' AND cancelled_at IS NULL;
DROP INDEX orders.uq_orders_opening_receivables_on_account;
CREATE UNIQUE INDEX uq_orders_opening_receivables_on_account
    ON orders.opening_receivables (tenant_id, customer_lead_id, number, bill_date)
    WHERE kind = 'on_account' AND number <> '' AND cancelled_at IS NULL;
DROP INDEX orders.uq_orders_opening_receivables_difference;
CREATE UNIQUE INDEX uq_orders_opening_receivables_difference
    ON orders.opening_receivables (tenant_id, customer_lead_id)
    WHERE kind = 'difference' AND cancelled_at IS NULL;
DROP INDEX orders.uq_orders_opening_receivables_source_key;
CREATE UNIQUE INDEX uq_orders_opening_receivables_source_key
    ON orders.opening_receivables (tenant_id, source_key)
    WHERE source_key IS NOT NULL AND cancelled_at IS NULL;

-- Two updates are allowed on a standing entry: filling a bill's empty number, and cancelling it.
CREATE OR REPLACE FUNCTION orders.guard_opening_receivable_update() RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    cancel_columns constant text[] := ARRAY['cancelled_at', 'cancel_reason', 'cancelled_by_membership_id', 'cancel_operator_person_id'];
BEGIN
    IF OLD.cancelled_at IS NOT NULL THEN
        RAISE EXCEPTION 'a cancelled opening receivable is history'
            USING ERRCODE = '23514', CONSTRAINT = 'orders_opening_receivables_cancelled_final';
    END IF;
    IF NEW.cancelled_at IS NOT NULL AND (to_jsonb(NEW) - cancel_columns) IS NOT DISTINCT FROM (to_jsonb(OLD) - cancel_columns) THEN
        RETURN NEW;
    END IF;
    IF OLD.kind <> 'bill' OR OLD.number <> '' OR NEW.number = ''
       OR (to_jsonb(NEW) - 'number') IS DISTINCT FROM (to_jsonb(OLD) - 'number') THEN
        RAISE EXCEPTION 'an opening receivable is never rewritten: only a bill''s missing number is filled'
            USING ERRCODE = '23514', CONSTRAINT = 'orders_opening_receivables_fill_only';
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
    IF EXISTS (SELECT 1 FROM orders.opening_receivables WHERE cancelled_at IS NOT NULL) THEN
        RAISE EXCEPTION 'cancelled opening receivables exist: rolling back would count them again';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

CREATE OR REPLACE FUNCTION orders.guard_opening_receivable_update() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF OLD.kind <> 'bill' OR OLD.number <> '' OR NEW.number = ''
       OR (to_jsonb(NEW) - 'number') IS DISTINCT FROM (to_jsonb(OLD) - 'number') THEN
        RAISE EXCEPTION 'an opening receivable is never rewritten: only a bill''s missing number is filled'
            USING ERRCODE = '23514', CONSTRAINT = 'orders_opening_receivables_fill_only';
    END IF;
    RETURN NEW;
END;
$$;

DROP INDEX orders.uq_orders_opening_receivables_bill;
CREATE UNIQUE INDEX uq_orders_opening_receivables_bill
    ON orders.opening_receivables (tenant_id, customer_lead_id, number, bill_date)
    WHERE kind = 'bill' AND number <> '';
DROP INDEX orders.uq_orders_opening_receivables_on_account;
CREATE UNIQUE INDEX uq_orders_opening_receivables_on_account
    ON orders.opening_receivables (tenant_id, customer_lead_id, number, bill_date)
    WHERE kind = 'on_account' AND number <> '';
DROP INDEX orders.uq_orders_opening_receivables_difference;
CREATE UNIQUE INDEX uq_orders_opening_receivables_difference
    ON orders.opening_receivables (tenant_id, customer_lead_id)
    WHERE kind = 'difference';
DROP INDEX orders.uq_orders_opening_receivables_source_key;
CREATE UNIQUE INDEX uq_orders_opening_receivables_source_key
    ON orders.opening_receivables (tenant_id, source_key)
    WHERE source_key IS NOT NULL;

ALTER TABLE orders.opening_receivables
    DROP CONSTRAINT orders_opening_receivables_cancelled_whole_check,
    DROP COLUMN cancelled_at,
    DROP COLUMN cancel_reason,
    DROP COLUMN cancelled_by_membership_id,
    DROP COLUMN cancel_operator_person_id;
-- +goose StatementEnd
