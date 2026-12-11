-- The Import inbox's default view, the open rows newest first (workbook importer final review M3).
--
-- GET /imports/inbox lists status = open unless asked otherwise (ListOpenInboxRowsPage). The only index
-- in its order, idx_imports_inbox_rows_tenant_created, holds every status, and resolved rows are never
-- deleted: a migrated company's open page walked past thousands of resolved rows and filtered them
-- through the heap. This partial index holds the open rows only, in the page's order; the query names
-- status = 'open' literally, so the generic plan uses it too.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';
CREATE INDEX idx_imports_inbox_rows_open_created ON imports.inbox_rows (tenant_id, created_at DESC, id DESC)
    WHERE status = 'open';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';
DROP INDEX IF EXISTS imports.idx_imports_inbox_rows_open_created;
-- +goose StatementEnd
