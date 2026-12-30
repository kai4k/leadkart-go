-- Uploaded files and built export files, kept in Postgres in place of the object store (ADR 0098).
-- A file is written once. Only an export file is ever deleted: an upload is a business record (ADR 0071).
--
-- Objects already in a development bucket are not copied across: upload them again.

-- +goose Up
-- +goose StatementBegin
CREATE TABLE common.stored_files (
    tenant_id    UUID        NOT NULL,
    object_key   TEXT        NOT NULL CHECK (char_length(object_key) <= 200),
    content_type TEXT        NOT NULL CHECK (char_length(content_type) <= 200),
    body         BYTEA       NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, object_key)
);
ALTER TABLE common.stored_files ENABLE ROW LEVEL SECURITY;
ALTER TABLE common.stored_files FORCE ROW LEVEL SECURITY;
CREATE POLICY common_stored_files_select ON common.stored_files FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY common_stored_files_insert ON common.stored_files FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY common_stored_files_delete ON common.stored_files FOR DELETE
    USING ((tenant_id = app.current_tenant() OR app.is_platform()) AND object_key LIKE 't/%/exports/%');
COMMENT ON TABLE common.stored_files IS 'no-author: bytes only; the row that points at a file (documents upload, export request, employee document) carries the author';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while a file is stored.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM common.stored_files) THEN
        RAISE EXCEPTION 'migration 20261231901001 down: files are stored (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
DROP TABLE common.stored_files;
-- +goose StatementEnd
