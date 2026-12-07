-- LeadKart Go — the imports module: the import log (plan 2026-12-07 Plan 2 Task 5, ADR 0080).
--
-- One line per bulk import of a company, whatever kind it created, read by each app's import view
-- as "Past imports" (GET /api/v1/imports?kind=). The module has no business rules: the line is fed
-- only by the chunk events of the module that owns each kind (a committed chunk adds what it
-- created, a refused chunk adds the rows that failed and stops the import, the last committed chunk
-- finishes it), so no module writes another's records.
--
-- imports.import_chunks is the natural-key ledger: events arrive at least once, and a chunk whose id
-- is already here is not counted again. A refused chunk retried under the same X-Command-Id carries
-- the same id (bulkimport.RefusalChunkID), so it counts once too. Its row references the line
-- DEFERRABLE: the first chunk's ledger row is written before its line, in the same transaction.
--
-- The line is keyed by (tenant_id, id): the import id is minted by the client, so another company
-- may send an id a company already used, and gets a line of its own (never another's, never a
-- refused write). Chunk ids stay a global key: a committed chunk's id is random (server-minted) and
-- a refused chunk's id is derived from the tenant, the import and the command.
--
-- Nothing is ever deleted (ADR 0071): the application holds no DELETE on either table and the ledger
-- is append-only (20261207020003_imports_grants.sql). Tenant RLS with FORCE, policy on tenant_id, as
-- every module table; no DELETE policy.
--
-- +goose Up
-- +goose StatementBegin

CREATE SCHEMA IF NOT EXISTS imports;

CREATE TABLE imports.import_log (
    -- the browser's import id, minted once per import; unique within the company
    id                  uuid        NOT NULL,
    tenant_id           uuid        NOT NULL,
    kind                text        NOT NULL CHECK (kind IN ('suppliers','products','users','leads','customer_accounts')),
    file_name           text        NOT NULL CHECK (char_length(file_name) BETWEEN 1 AND 255),
    -- who ran it: a member of the company, or LeadKart staff inside the operator scope (never both)
    actor_membership_id uuid        NULL,
    operator_person_id  uuid        NULL,
    -- the earliest and the newest chunk recorded
    started_at          timestamptz NOT NULL,
    updated_at          timestamptz NOT NULL,
    created_count       integer     NOT NULL DEFAULT 0 CHECK (created_count >= 0),
    failed_count        integer     NOT NULL DEFAULT 0 CHECK (failed_count >= 0),
    status              text        NOT NULL CHECK (status IN ('running','done','stopped')),
    CONSTRAINT chk_imports_import_log_one_actor CHECK (actor_membership_id IS NULL OR operator_person_id IS NULL),
    CONSTRAINT chk_imports_import_log_times CHECK (updated_at >= started_at),
    PRIMARY KEY (tenant_id, id)
);
-- "Past imports" of one kind, newest first (keyset on started_at, id)
CREATE INDEX idx_imports_import_log_tenant_kind_started ON imports.import_log (tenant_id, kind, started_at DESC, id DESC);

CREATE TABLE imports.import_chunks (
    chunk_id    uuid        PRIMARY KEY,
    import_id   uuid        NOT NULL,
    tenant_id   uuid        NOT NULL,
    outcome     text        NOT NULL CHECK (outcome IN ('committed','refused')),
    created     integer     NOT NULL CHECK (created >= 0),
    failed      integer     NOT NULL CHECK (failed >= 0),
    -- when the chunk committed or was refused (the event's time)
    recorded_at timestamptz NOT NULL,
    CONSTRAINT chk_imports_import_chunks_outcome_counts CHECK (
        (outcome = 'committed' AND failed = 0) OR (outcome = 'refused' AND created = 0)),
    CONSTRAINT fk_imports_import_chunks_line FOREIGN KEY (tenant_id, import_id)
        REFERENCES imports.import_log (tenant_id, id) DEFERRABLE INITIALLY DEFERRED
);
CREATE INDEX idx_imports_import_chunks_import ON imports.import_chunks (tenant_id, import_id);

ALTER TABLE imports.import_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE imports.import_log FORCE ROW LEVEL SECURITY;
CREATE POLICY import_log_select ON imports.import_log FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY import_log_insert ON imports.import_log FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY import_log_update ON imports.import_log FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE imports.import_chunks ENABLE ROW LEVEL SECURITY;
ALTER TABLE imports.import_chunks FORCE ROW LEVEL SECURITY;
CREATE POLICY import_chunks_select ON imports.import_chunks FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY import_chunks_insert ON imports.import_chunks FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON SCHEMA imports IS 'Imports module: the import log (one line per bulk import, fed by each kind''s chunk events).';
COMMENT ON TABLE imports.import_log IS 'One line per bulk import of a company; never deleted (ADR 0071, ADR 0080).';
COMMENT ON TABLE imports.import_chunks IS 'Natural-key ledger of the chunks recorded on a line: each chunk counts once; append-only.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP SCHEMA IF EXISTS imports CASCADE;

-- +goose StatementEnd
