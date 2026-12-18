-- LeadKart Go — the lead follow-ups import (CRM lists part B, Task 10).
--
-- A call a workbook row brought carries the import and the row's source key (the record is its own claim, as a
-- lead's is: design 2026-12-12 §4.2.1, ADR 0084), and the name the file gave of who made it when no member
-- matched (by_name). The key is unique in the company: a rerun finds it already there. crm.call_logs stays
-- append-only (ADR 0060): nothing here adds an UPDATE or a DELETE.
--
-- Pre-launch: no backfill.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE crm.call_logs
    ADD COLUMN import_id  uuid NULL,
    ADD COLUMN source_key text NULL,
    ADD COLUMN by_name    text NULL,
    ADD CONSTRAINT chk_call_logs_origin CHECK ((import_id IS NULL) = (source_key IS NULL)),
    ADD CONSTRAINT chk_call_logs_source_key CHECK (source_key IS NULL OR char_length(source_key) BETWEEN 1 AND 200),
    ADD CONSTRAINT chk_call_logs_by_name CHECK (by_name IS NULL OR (import_id IS NOT NULL AND char_length(by_name) BETWEEN 1 AND 200));

CREATE UNIQUE INDEX uq_call_logs_source_key
    ON crm.call_logs (tenant_id, source_key)
    WHERE source_key IS NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX crm.uq_call_logs_source_key;
ALTER TABLE crm.call_logs
    DROP CONSTRAINT chk_call_logs_by_name,
    DROP CONSTRAINT chk_call_logs_source_key,
    DROP CONSTRAINT chk_call_logs_origin,
    DROP COLUMN by_name,
    DROP COLUMN source_key,
    DROP COLUMN import_id;
-- +goose StatementEnd
