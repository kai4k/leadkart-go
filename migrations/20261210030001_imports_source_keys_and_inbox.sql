-- LeadKart Go — the workbook importer's landing core (ADR 0081): the source-key ledger and the
-- Import inbox, and the import log's per-row chunks.
--
-- 1. imports.source_keys: (company, kind, source key) → the record an imported row became, and the
--    import that claimed it. Unique per (company, kind) only: MARG numbers items and accounts apart,
--    so product 1001 and supplier 1001 are two keys. A key is claimed once and never changed or
--    deleted (no UPDATE, no DELETE for the application: 20261210030002). A claim of a taken key
--    writes nothing (INSERT ... ON CONFLICT DO NOTHING, the row count compared): the chunk rolls
--    back whole.
-- 2. imports.inbox_rows: the to-fix rows a per-row commit could not place, each with a copy of its
--    payload, its reasons and the parent it waits for. At most one open row per (company, kind, key,
--    payload fingerprint): a hold upserts against that unique partial index, so a re-run, or two
--    imports holding the same row at once, refresh one open twin. Open rows are looked up by key (a
--    claim resolving them) and by parent (a fixed parent's waiting children) through the partial
--    indexes on open rows. A row is resolved (the record it became) or dismissed (with a reason),
--    never deleted (no DELETE for the application).
--    Both tables take only the five kinds that land per row; users and leads keep the all-or-nothing
--    contract and never reach them.
-- 3. imports.import_log and imports.import_chunks: the kinds gain batches and opening_bills; a
--    committed chunk may now carry failed rows (a per-row commit's to-fix rows), and a retry from the
--    inbox is its own outcome, 'retried' (failed 0).
--
-- Author columns (ADR 0080 precedent, controller ruling H1): an import runs as a member of the
-- company or as a LeadKart operator inside an impersonation session, who has no membership there:
-- created_by_membership_id is NULL for the operator, whose person id is operator_person_id instead.
-- Exactly one of the two is set.
--
-- Tenant RLS with FORCE, policies on tenant_id, as every module table; no DELETE policy.
--
-- Pre-launch: no backfill; both tables are new and the CHECK swaps on the log only widen what is
-- allowed.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE imports.import_log DROP CONSTRAINT import_log_kind_check;
ALTER TABLE imports.import_log ADD CONSTRAINT import_log_kind_check
    CHECK (kind IN ('suppliers','products','batches','users','leads','customer_accounts','opening_bills'));

ALTER TABLE imports.import_chunks DROP CONSTRAINT import_chunks_outcome_check;
ALTER TABLE imports.import_chunks DROP CONSTRAINT chk_imports_import_chunks_outcome_counts;
ALTER TABLE imports.import_chunks ADD CONSTRAINT import_chunks_outcome_check
    CHECK (outcome IN ('committed','refused','retried'));
ALTER TABLE imports.import_chunks ADD CONSTRAINT chk_imports_import_chunks_outcome_counts CHECK (
    outcome = 'committed' OR (outcome = 'retried' AND failed = 0) OR (outcome = 'refused' AND created = 0));

CREATE TABLE imports.source_keys (
    tenant_id                uuid        NOT NULL,
    kind                     text        NOT NULL
        CHECK (kind IN ('suppliers','products','batches','customer_accounts','opening_bills')),
    -- opaque, compared exactly (the exporter keeps it stable)
    source_key               text        NOT NULL CHECK (char_length(source_key) BETWEEN 1 AND 200),
    record_id                uuid        NOT NULL,
    import_id                uuid        NOT NULL,
    created_at               timestamptz NOT NULL,
    created_by_membership_id uuid        NULL,
    operator_person_id       uuid        NULL,
    CONSTRAINT chk_imports_source_keys_one_author CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1),
    PRIMARY KEY (tenant_id, kind, source_key)
);
-- what one import claimed
CREATE INDEX idx_imports_source_keys_tenant_import ON imports.source_keys (tenant_id, import_id);

CREATE TABLE imports.inbox_rows (
    id                              uuid        PRIMARY KEY,
    tenant_id                       uuid        NOT NULL,
    -- the import that first held the row (its log line counts it), and the one that last held or
    -- refreshed it
    import_id                       uuid        NOT NULL,
    last_import_id                  uuid        NOT NULL,
    kind                            text        NOT NULL
        CHECK (kind IN ('suppliers','products','batches','customer_accounts','opening_bills')),
    -- '' when the key itself is to fix (blank, or over 200 characters): the payload keeps it
    source_key                      text        NOT NULL CHECK (char_length(source_key) <= 200),
    -- SHA-256 of the payload's canonical JSON: an open row with the same kind, key and fingerprint
    -- is the row's twin
    fingerprint                     bytea       NOT NULL CHECK (octet_length(fingerprint) = 32),
    payload                         jsonb       NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
    reasons                         jsonb       NOT NULL CHECK (jsonb_typeof(reasons) = 'array' AND jsonb_array_length(reasons) >= 1),
    waiting_for_kind                varchar(32) NULL
        CHECK (waiting_for_kind IN ('suppliers','products','batches','customer_accounts','opening_bills')),
    waiting_for_key                 text        NULL CHECK (char_length(waiting_for_key) BETWEEN 1 AND 200),
    status                          text        NOT NULL CHECK (status IN ('open','resolved','dismissed')),
    record_id                       uuid        NULL,
    resolved_state                  text        NULL CHECK (resolved_state IN ('created','incomplete','already_there')),
    dismiss_reason                  text        NULL CHECK (char_length(dismiss_reason) BETWEEN 1 AND 300),
    dismissed_by_membership_id      uuid        NULL,
    dismissed_by_operator_person_id uuid        NULL,
    created_by_membership_id        uuid        NULL,
    operator_person_id              uuid        NULL,
    created_at                      timestamptz NOT NULL,
    updated_at                      timestamptz NOT NULL,
    version                         integer     NOT NULL DEFAULT 0 CHECK (version >= 0),
    CONSTRAINT chk_imports_inbox_rows_one_author CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1),
    CONSTRAINT chk_imports_inbox_rows_waiting_for CHECK ((waiting_for_kind IS NULL) = (waiting_for_key IS NULL)),
    CONSTRAINT chk_imports_inbox_rows_state CHECK (
        (status = 'open' AND record_id IS NULL AND resolved_state IS NULL AND dismiss_reason IS NULL
            AND dismissed_by_membership_id IS NULL AND dismissed_by_operator_person_id IS NULL)
        OR (status = 'resolved' AND record_id IS NOT NULL AND resolved_state IS NOT NULL AND dismiss_reason IS NULL
            AND dismissed_by_membership_id IS NULL AND dismissed_by_operator_person_id IS NULL)
        OR (status = 'dismissed' AND record_id IS NULL AND resolved_state IS NULL AND dismiss_reason IS NOT NULL
            AND num_nonnulls(dismissed_by_membership_id, dismissed_by_operator_person_id) = 1)),
    CONSTRAINT chk_imports_inbox_rows_times CHECK (updated_at >= created_at)
);
-- one open twin per (company, kind, key, payload): the hold's upsert target; also open rows by key, for a
-- claim resolving them
CREATE UNIQUE INDEX uq_imports_inbox_rows_open_twin ON imports.inbox_rows (tenant_id, kind, source_key, fingerprint)
    WHERE status = 'open';
-- open rows by the parent they wait for: a fixed or dismissed parent's children
CREATE INDEX idx_imports_inbox_rows_open_waiting ON imports.inbox_rows (tenant_id, waiting_for_kind, waiting_for_key)
    WHERE status = 'open' AND waiting_for_kind IS NOT NULL;
-- one import's rows (first held, or refreshed last)
CREATE INDEX idx_imports_inbox_rows_tenant_import ON imports.inbox_rows (tenant_id, import_id);
CREATE INDEX idx_imports_inbox_rows_tenant_last_import ON imports.inbox_rows (tenant_id, last_import_id);
-- the inbox list, newest first (keyset on created_at, id)
CREATE INDEX idx_imports_inbox_rows_tenant_created ON imports.inbox_rows (tenant_id, created_at DESC, id DESC);

ALTER TABLE imports.source_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE imports.source_keys FORCE ROW LEVEL SECURITY;
CREATE POLICY source_keys_select ON imports.source_keys FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY source_keys_insert ON imports.source_keys FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE imports.inbox_rows ENABLE ROW LEVEL SECURITY;
ALTER TABLE imports.inbox_rows FORCE ROW LEVEL SECURITY;
CREATE POLICY inbox_rows_select ON imports.inbox_rows FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY inbox_rows_insert ON imports.inbox_rows FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY inbox_rows_update ON imports.inbox_rows FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE imports.source_keys IS 'Source-key ledger: (company, kind, source key) → the record an imported row became; claimed once, never changed or deleted (ADR 0081).';
COMMENT ON TABLE imports.inbox_rows IS 'Import inbox: the to-fix rows of per-row imports; resolved or dismissed, never deleted (ADR 0081).';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Final review I2: the Down refuses while the table holds rows (pre-launch rollback of an empty
-- schema only). is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM imports.source_keys) THEN
        RAISE EXCEPTION 'migration 20261210030001 down: imports.source_keys holds rows; a rollback never destroys business records (roll forward instead)';
    END IF;
    IF EXISTS (SELECT 1 FROM imports.inbox_rows) THEN
        RAISE EXCEPTION 'migration 20261210030001 down: imports.inbox_rows holds rows; a rollback never destroys business records (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

-- ADR 0081: the ledger and the inbox go with this migration (a rollback before launch only).
DROP TABLE imports.inbox_rows;
DROP TABLE imports.source_keys;

ALTER TABLE imports.import_chunks DROP CONSTRAINT chk_imports_import_chunks_outcome_counts;
ALTER TABLE imports.import_chunks DROP CONSTRAINT import_chunks_outcome_check;
ALTER TABLE imports.import_chunks ADD CONSTRAINT import_chunks_outcome_check CHECK (outcome IN ('committed','refused'));
ALTER TABLE imports.import_chunks ADD CONSTRAINT chk_imports_import_chunks_outcome_counts CHECK (
    (outcome = 'committed' AND failed = 0) OR (outcome = 'refused' AND created = 0));

ALTER TABLE imports.import_log DROP CONSTRAINT import_log_kind_check;
ALTER TABLE imports.import_log ADD CONSTRAINT import_log_kind_check
    CHECK (kind IN ('suppliers','products','users','leads','customer_accounts'));
-- +goose StatementEnd
