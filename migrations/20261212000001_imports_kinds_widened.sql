-- The import kinds of the conformance plan (design 2026-12-12 §5 row 1): the imports module's CHECK
-- lists allow customers, opening_receivables and opening_payables (ADR 0081, the per-row landing
-- core; conformance L0 fix round 1).
--
-- L0 renamed the customers' open-bills kind to opening_receivables (bulkimport.KindOpeningReceivables)
-- and named customers and opening_payables; the CHECK lists of 20261210030001 still said opening_bills,
-- so an opening-bills commit failed its claim until IM1. These swaps only widen what is allowed: every
-- kind they allowed before is still allowed (IM1 narrows the lists to bulkimport.Kinds when it moves
-- the ledger), so no row is touched.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE imports.import_log DROP CONSTRAINT import_log_kind_check;
ALTER TABLE imports.import_log ADD CONSTRAINT import_log_kind_check
    CHECK (kind IN ('suppliers','products','batches','users','leads','customers','customer_accounts',
                    'opening_bills','opening_receivables','opening_payables'));

ALTER TABLE imports.source_keys DROP CONSTRAINT source_keys_kind_check;
ALTER TABLE imports.source_keys ADD CONSTRAINT source_keys_kind_check
    CHECK (kind IN ('suppliers','products','batches','customers','customer_accounts',
                    'opening_bills','opening_receivables','opening_payables'));

ALTER TABLE imports.inbox_rows DROP CONSTRAINT inbox_rows_kind_check;
ALTER TABLE imports.inbox_rows ADD CONSTRAINT inbox_rows_kind_check
    CHECK (kind IN ('suppliers','products','batches','customers','customer_accounts',
                    'opening_bills','opening_receivables','opening_payables'));

ALTER TABLE imports.inbox_rows DROP CONSTRAINT inbox_rows_waiting_for_kind_check;
ALTER TABLE imports.inbox_rows ADD CONSTRAINT inbox_rows_waiting_for_kind_check
    CHECK (waiting_for_kind IN ('suppliers','products','batches','customers','customer_accounts',
                                'opening_bills','opening_receivables','opening_payables'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- The narrower lists refuse a row of a new kind: the Down refuses while any exists (a rollback never
-- destroys business records; roll forward instead). is_platform lets the check see every company's
-- rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM imports.import_log WHERE kind IN ('customers','opening_receivables','opening_payables'))
        OR EXISTS (SELECT 1 FROM imports.source_keys WHERE kind IN ('customers','opening_receivables','opening_payables'))
        OR EXISTS (SELECT 1 FROM imports.inbox_rows WHERE kind IN ('customers','opening_receivables','opening_payables')
                   OR waiting_for_kind IN ('customers','opening_receivables','opening_payables')) THEN
        RAISE EXCEPTION 'migration 20261212000001 down: rows of a widened import kind exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

ALTER TABLE imports.inbox_rows DROP CONSTRAINT inbox_rows_waiting_for_kind_check;
ALTER TABLE imports.inbox_rows ADD CONSTRAINT inbox_rows_waiting_for_kind_check
    CHECK (waiting_for_kind IN ('suppliers','products','batches','customer_accounts','opening_bills'));

ALTER TABLE imports.inbox_rows DROP CONSTRAINT inbox_rows_kind_check;
ALTER TABLE imports.inbox_rows ADD CONSTRAINT inbox_rows_kind_check
    CHECK (kind IN ('suppliers','products','batches','customer_accounts','opening_bills'));

ALTER TABLE imports.source_keys DROP CONSTRAINT source_keys_kind_check;
ALTER TABLE imports.source_keys ADD CONSTRAINT source_keys_kind_check
    CHECK (kind IN ('suppliers','products','batches','customer_accounts','opening_bills'));

ALTER TABLE imports.import_log DROP CONSTRAINT import_log_kind_check;
ALTER TABLE imports.import_log ADD CONSTRAINT import_log_kind_check
    CHECK (kind IN ('suppliers','products','batches','users','leads','customer_accounts','opening_bills'));
-- +goose StatementEnd
