-- LeadKart Go — the source-key ledger goes (conformance design 2026-12-12 §4.2.3, Task X3; ADR 0084).
--
-- imports.source_keys was the imports module's store of (company, kind, source key) → record, which
-- every per-row kind claimed through in the chunk's transaction. Each owning module now keeps its own
-- keys on its records (their source_key columns are the claim) and the Import inbox follows the chunk
-- events (imports.claimed_keys, 20261212060001), so nothing reads or writes the ledger. Pre-launch: no
-- backfill; the table holds no record of its own (it mirrored the keys the modules' records carry).
--
-- The Down recreates the empty table with the shape the previous migrations left it.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP TABLE imports.source_keys;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE TABLE imports.source_keys (
    tenant_id                uuid        NOT NULL,
    kind                     text        NOT NULL
        CONSTRAINT source_keys_kind_check
        CHECK (kind IN ('suppliers','products','batches','customers','customer_accounts',
                        'opening_bills','opening_receivables','opening_payables')),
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

ALTER TABLE imports.source_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE imports.source_keys FORCE ROW LEVEL SECURITY;
CREATE POLICY source_keys_select ON imports.source_keys FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY source_keys_insert ON imports.source_keys FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE imports.source_keys IS 'Source-key ledger: (company, kind, source key) → the record an imported row became; claimed once, never changed or deleted (ADR 0081).';

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT ON imports.source_keys TO leadkart_app;
        REVOKE UPDATE, DELETE ON imports.source_keys FROM leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd
