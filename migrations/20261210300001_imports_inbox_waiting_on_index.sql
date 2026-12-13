-- The Import inbox's children in every status (workbook importer, Task 11 review I2).
--
-- A row's read (GET /imports/inbox/{rowId}, and the answer of every retry and dismissal) lists the rows
-- that wait or waited for it, whatever their status (ListInboxRowsWaitingOn). The only index over the
-- parent columns, idx_imports_inbox_rows_open_waiting, is partial on status = 'open', so that read fell
-- back to a tenant-leading index and filtered the company's whole inbox (rows are never deleted) through
-- the heap. This index serves it in every status; the open-only index stays for the retry's and the
-- dismissal's open children, the hot path, where it is the smaller of the two.

-- +goose Up
CREATE INDEX idx_imports_inbox_rows_tenant_waiting ON imports.inbox_rows (tenant_id, waiting_for_kind, waiting_for_key);

-- +goose Down
DROP INDEX IF EXISTS imports.idx_imports_inbox_rows_tenant_waiting;
