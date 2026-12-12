-- LeadKart Go — the Import inbox as a projection of the chunk events (conformance design 2026-12-12
-- §4.2.3, Task IM1).
--
-- 1. imports.claimed_keys: the read model of the keys the records carry. A per-row kind's chunk event
--    names the keys its created and incomplete rows claimed (bulkimport.Claim); the inbox's apply adds
--    each (company, kind, source key) → the record it became, insert-if-absent, and resolves the open
--    rows of those keys with it. A hold that arrives after its key's claim is added resolved as
--    already_there from this table, so claim and hold converge in either order. It mirrors the records
--    (their source_key columns are the claim itself); it is a projection, never the source of truth,
--    and no module reads it. A key is added once and never rewritten or deleted (SELECT and INSERT
--    only: 20261212060002_imports_claimed_keys_grants.sql; ADR 0071).
-- 2. The kind CHECK lists of imports.import_log and imports.inbox_rows (kind and waiting_for_kind) are
--    narrowed to bulkimport.Kinds: the import log takes the eight kinds, the inbox the seven that land
--    per row (not users). opening_bills and leads leave. The chunk ledger (imports.import_chunks) holds
--    no kind. imports.source_keys, the old ledger, keeps its list until the table goes with the old
--    import seam (Task X3).
--
-- Pre-launch: no backfill; the table is new and no row of a removed kind exists.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE TABLE imports.claimed_keys (
    tenant_id  uuid        NOT NULL,
    kind       text        NOT NULL
        CHECK (kind IN ('suppliers','products','batches','customers','customer_accounts',
                        'opening_receivables','opening_payables')),
    -- opaque, compared exactly (the exporter keeps it stable)
    source_key text        NOT NULL CHECK (char_length(source_key) BETWEEN 1 AND 200),
    record_id  uuid        NOT NULL,
    -- when the inbox applied the claim
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, kind, source_key)
);

ALTER TABLE imports.claimed_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE imports.claimed_keys FORCE ROW LEVEL SECURITY;
CREATE POLICY claimed_keys_select ON imports.claimed_keys FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY claimed_keys_insert ON imports.claimed_keys FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE imports.claimed_keys IS 'Read model of the source keys the records carry: (company, kind, source key) → record; fed by the chunk events, insert-if-absent, never changed or deleted (conformance design 2026-12-12 §4.2.3).';

ALTER TABLE imports.import_log DROP CONSTRAINT import_log_kind_check;
ALTER TABLE imports.import_log ADD CONSTRAINT import_log_kind_check
    CHECK (kind IN ('suppliers','products','batches','users','customers','customer_accounts',
                    'opening_receivables','opening_payables'));

ALTER TABLE imports.inbox_rows DROP CONSTRAINT inbox_rows_kind_check;
ALTER TABLE imports.inbox_rows ADD CONSTRAINT inbox_rows_kind_check
    CHECK (kind IN ('suppliers','products','batches','customers','customer_accounts',
                    'opening_receivables','opening_payables'));

ALTER TABLE imports.inbox_rows DROP CONSTRAINT inbox_rows_waiting_for_kind_check;
ALTER TABLE imports.inbox_rows ADD CONSTRAINT inbox_rows_waiting_for_kind_check
    CHECK (waiting_for_kind IN ('suppliers','products','batches','customers','customer_accounts',
                                'opening_receivables','opening_payables'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- The Down refuses while the table holds rows (pre-launch rollback of an empty schema only): a
-- rollback never destroys what the projection holds (roll forward instead). is_platform lets the
-- check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM imports.claimed_keys) THEN
        RAISE EXCEPTION 'migration 20261212060001 down: imports.claimed_keys holds rows (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP TABLE imports.claimed_keys;

-- Back to the lists of 20261212000001 (wider, so no row can break them).
ALTER TABLE imports.inbox_rows DROP CONSTRAINT inbox_rows_waiting_for_kind_check;
ALTER TABLE imports.inbox_rows ADD CONSTRAINT inbox_rows_waiting_for_kind_check
    CHECK (waiting_for_kind IN ('suppliers','products','batches','customers','customer_accounts',
                                'opening_bills','opening_receivables','opening_payables'));

ALTER TABLE imports.inbox_rows DROP CONSTRAINT inbox_rows_kind_check;
ALTER TABLE imports.inbox_rows ADD CONSTRAINT inbox_rows_kind_check
    CHECK (kind IN ('suppliers','products','batches','customers','customer_accounts',
                    'opening_bills','opening_receivables','opening_payables'));

ALTER TABLE imports.import_log DROP CONSTRAINT import_log_kind_check;
ALTER TABLE imports.import_log ADD CONSTRAINT import_log_kind_check
    CHECK (kind IN ('suppliers','products','batches','users','leads','customers','customer_accounts',
                    'opening_bills','opening_receivables','opening_payables'));
-- +goose StatementEnd
